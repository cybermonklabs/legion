package goingapi

import (
	"net/http"
	"strings"
	"testing"
)

func TestTheCatalogueRefusesAnUndoThatWouldWriteWithoutCheckingTheRecord(t *testing.T) {
	t.Parallel()
	since := Since{Read: "GET /api/v2/notes/{id}", Members: []string{"body"}, Match: true}
	for _, tc := range []struct {
		name    string
		undo    Undo
		since   Since
		refused bool
	}{
		{"an Undo that writes earlier values with no Since read", Undo{Method: http.MethodPut, Pattern: "/api/v2/notes/{id}", Earlier: []string{"body"}}, Since{}, true},
		{"an Undo that writes earlier values and names a Compare with no Since read",
			Undo{Method: http.MethodPut, Pattern: "/api/v2/notes/{id}", Earlier: []string{"body"}, Compare: []string{"body"}}, Since{}, true},
		{"an Undo that compares nothing", Undo{Method: http.MethodDelete, Pattern: "/api/v2/notes/{id}"}, Since{}, true},
		{"an Undo held for a member that compares nothing", Undo{Method: http.MethodDelete, Pattern: "/api/v2/notes/{id}", Compare: []string{"body"},
			Held: map[string]Undo{"suggestion": {Method: http.MethodPut, Pattern: "/api/v2/notes/{id}/state", Body: map[string]any{"state": "rejected"}}}}, Since{}, true},
		{"an Undo that writes earlier values over a Since read", Undo{Method: http.MethodPut, Pattern: "/api/v2/notes/{id}", Earlier: []string{"body"}}, since, false},
		{"an Undo that compares what the row made", Undo{Method: http.MethodDelete, Pattern: "/api/v2/notes/{id}", Compare: []string{"body"},
			Held: map[string]Undo{"suggestion": {Method: http.MethodPut, Pattern: "/api/v2/notes/{id}/state", Body: map[string]any{"state": "rejected"}, Compare: []string{"suggestion"}}}}, Since{}, false},
		{"an Undo whose body the route's answer gives", Undo{Method: http.MethodPost, Pattern: "/api/v2/notes/{id}/edits", Answer: "undo"}, Since{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write := Operation{Name: "POST /api/v2/notes/{id}/edits", Method: http.MethodPost, Pattern: "/api/v2/notes/{id}/edits", Undo: tc.undo, Since: tc.since}
			_, err := New([]Operation{write}, nil, nil)
			if refused := err != nil && strings.Contains(err.Error(), "without checking that its record still holds what the row wrote"); refused != tc.refused || !refused && err != nil {
				t.Errorf("the catalogue with %s answered %v, want refused %t", tc.name, err, tc.refused)
			}
		})
	}
}
