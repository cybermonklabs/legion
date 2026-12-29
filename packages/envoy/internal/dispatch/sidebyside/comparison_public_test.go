package sidebyside

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestComparisonContextCarriesIdentityFromRepliesIntoStoredRows(t *testing.T) {
	t.Parallel()
	c := NewComparisonContext()
	leftID, rightID := "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	at := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	left := ComparisonAnswer{Status: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"id":"` + leftID + `"}`), Started: at, Finished: at.Add(time.Second)}
	right := ComparisonAnswer{Status: 201, Header: left.Header, Body: []byte(`{"id":"` + rightID + `"}`), Started: at.Add(2 * time.Second), Finished: at.Add(3 * time.Second)}
	if got, err := c.Answers("POST /notes", left, right); err != nil || len(got) != 0 {
		t.Fatalf("reply differences %+v, error %v", got, err)
	}
	shapes := map[string]ComparisonTable{"notes": {Name: "notes", Key: []string{"id"}}}
	leftRows := []ComparisonChange{{Table: "notes", Op: "INSERT", New: map[string]any{"id": leftID, "text": "same"}}}
	rightRows := []ComparisonChange{{Table: "notes", Op: "INSERT", New: map[string]any{"id": rightID, "text": "same"}}}
	if got := c.Rows(0, shapes, leftRows, rightRows); len(got) != 0 {
		t.Fatalf("stored differences %+v, want none", got)
	}
	rightRows[0].New["text"] = "different"
	if got := c.Rows(0, shapes, leftRows, rightRows); len(got) != 1 || got[0].Where != "table notes column text" {
		t.Fatalf("stored differences %+v, want the changed text", got)
	}
	left.Body, right.Body = []byte(`{"id":"`+leftID+`"}`), []byte(`{"id":"9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"}`)
	if got, err := c.Answers("GET /notes/{id}", left, right); err != nil || len(got) != 1 || got[0].Where != "body /id" {
		t.Fatalf("later reply differences %+v, error %v; want the remapped id", got, err)
	}
}

func TestComparisonContextRequiresAuthenticatedQuestionMapStateBeforeEquality(t *testing.T) {
	t.Parallel()
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`not json`), json.RawMessage(`null`)} {
		c := NewComparisonContext()
		left := ComparisonAnswer{Status: 200, Header: http.Header{"Etag": {`"qm3.left"`}}, Body: []byte(`{}`), QuestionMapState: raw}
		right := left
		if got, err := c.Answers("GET /api/v1/references/questions", left, right); err == nil || len(got) != 0 {
			t.Fatal("an unopened or malformed question-map state did not fail before equality")
		}
	}
	c := NewComparisonContext()
	left := ComparisonAnswer{Status: 200, Header: http.Header{"Etag": {`"qm3.left"`}}, Body: []byte(`{}`), QuestionMapState: json.RawMessage(`{"dr":4}`)}
	right := ComparisonAnswer{Status: 200, Header: http.Header{"Etag": {`"qm3.right"`}}, Body: []byte(`{}`), QuestionMapState: json.RawMessage(`{"dr":4}`)}
	if got, err := c.Answers("GET /api/v1/references/questions", left, right); err != nil || len(got) != 0 {
		t.Fatalf("equal authenticated states: differences %+v, error %v", got, err)
	}
	right.QuestionMapState = json.RawMessage(`{"dr":5}`)
	if got, err := c.Answers("GET /api/v1/references/questions", left, right); err != nil || len(got) != 1 || got[0].Where != "header Etag" {
		t.Fatalf("changed authenticated state: differences %+v, error %v", got, err)
	}
	left.Header, right.Header = http.Header{}, http.Header{}
	left.QuestionMapState, right.QuestionMapState = nil, nil
	if got, err := c.Answers("GET /plain", left, right); err != nil || len(got) != 0 {
		t.Fatalf("ordinary answer: differences %+v, error %v", got, err)
	}
}

func TestComparisonContextReportsTheSideWhoseQuestionMapStateIsMissing(t *testing.T) {
	t.Parallel()
	c := NewComparisonContext()
	left := ComparisonAnswer{Status: 200, Header: http.Header{"Etag": {`"qm3.left"`}}, QuestionMapState: json.RawMessage(`{"dr":4}`)}
	right := ComparisonAnswer{Status: 200, Header: http.Header{"Etag": {`"qm3.right"`}}}
	if _, err := c.Answers("GET /api/v1/references/questions", left, right); err == nil || !strings.Contains(err.Error(), "head") {
		t.Fatal("the missing head state did not produce a side-specific error")
	}
}
