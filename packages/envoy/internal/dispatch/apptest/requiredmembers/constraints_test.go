package requiredmembers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

func TestIntersectionKeepsTheTightestBoundsAndBothRequiredSets(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"allOf":[{"type":"object","required":["name"],"properties":{"name":{"type":"string"},"count":{"type":"integer","minimum":1,"maximum":9}}},{"type":"object","required":["count"],"properties":{"count":{"type":"integer","minimum":3,"maximum":6}}}]}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"name":"seed","count":4}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range forms {
		var body map[string]any
		if err := json.Unmarshal(form.Sample.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body["count"].(float64) < 3 || body["count"].(float64) > 6 || body["name"] != "seed" {
			t.Fatalf("invalid intersection witness: %s", form.Sample.Body)
		}
		missing := map[string]bool{}
		for _, mutation := range form.Mutations {
			if mutation.Kind == Missing {
				missing[mutation.Pointer] = true
			}
		}
		if !missing["/body/name"] || !missing["/body/count"] {
			t.Fatalf("intersection deletions: %v", missing)
		}
	}
}

func TestAnyOfDeletionMustInvalidateTheCompleteBody(t *testing.T) {
	t.Parallel()
	document := schema{
		"paths": schema{
			"/api/v2/uploads": schema{
				"post": schema{
					"requestBody": schema{
						"required": true,
						"content": schema{
							"application/json": schema{
								"schema": schema{
									"type": "object",
									"properties": schema{
										"content": schema{"type": "object", "required": []any{"text"}, "properties": schema{"text": schema{"type": "string"}}},
										"file":    schema{"type": "object", "required": []any{"name"}, "properties": schema{"name": schema{"type": "string"}}},
									},
									"anyOf": []any{
										schema{"required": []any{"content"}},
										schema{"required": []any{"file"}},
									},
								},
							},
						},
					},
				},
			},
		},
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	operations, err := Read(encoded)
	if err != nil {
		t.Fatal(err)
	}
	sample := Sample{Target: "/api/v2/uploads", Type: "application/json", Body: json.RawMessage(`{"content":{"text":"red"},"file":{"name":"red.txt"}}`)}
	forms, err := operations[0].Forms(sample)
	if err != nil {
		t.Fatal(err)
	}
	sawBoth, sawContentOnly, sawFileOnly := false, false, false
	for _, form := range forms {
		var body map[string]any
		if err := json.Unmarshal(form.Sample.Body, &body); err != nil {
			t.Fatal(err)
		}
		both := body["content"] != nil && body["file"] != nil
		if both {
			sawBoth = true
		}
		contentDeletion, fileDeletion := false, false
		for _, mutation := range form.Mutations {
			if mutation.Kind != Missing {
				continue
			}
			contentDeletion = contentDeletion || mutation.Pointer == "/body/content"
			fileDeletion = fileDeletion || mutation.Pointer == "/body/file"
			if mutation.Pointer == "/body" {
				continue
			}
			var changed any
			if err := json.Unmarshal(mutation.Sample.Body, &changed); err != nil {
				t.Fatal(err)
			}
			if operations[0].validSchema(operations[0].Body, changed) == nil {
				t.Fatalf("%s %s is still valid against the complete anyOf", form.Name, mutation.Pointer)
			}
		}
		if both && (contentDeletion || fileDeletion) {
			t.Fatalf("deleting one alternative from a both-present witness must not demand a refusal: %s", form.Sample.Body)
		}
		if body["content"] != nil && body["file"] == nil {
			sawContentOnly = true
			if !contentDeletion {
				t.Fatal("content-only witness must still demand refusal after deleting content")
			}
		}
		if body["file"] != nil && body["content"] == nil {
			sawFileOnly = true
			if !fileDeletion {
				t.Fatal("file-only witness must still demand refusal after deleting file")
			}
		}
	}
	if !sawBoth || !sawContentOnly || !sawFileOnly {
		t.Fatalf("witness coverage: both=%t content-only=%t file-only=%t", sawBoth, sawContentOnly, sawFileOnly)
	}
	run := func(acceptNeither bool) ([]Mismatch, error) {
		fixture := stubFixture{
			doc:     encoded,
			prepare: func(Operation) (Sample, error) { return sample, nil },
			send: func(request Request) (Answer, error) {
				var body map[string]any
				status := http.StatusCreated
				switch {
				case json.Unmarshal(request.Sample.Body, &body) != nil:
					status = http.StatusBadRequest
				case body["content"] == nil && body["file"] == nil && !acceptNeither:
					status = http.StatusUnprocessableEntity
				case body["content"] != nil && object(body["content"])["text"] == nil:
					status = http.StatusBadRequest
				case body["file"] != nil && object(body["file"])["name"] == nil:
					status = http.StatusBadRequest
				}
				return Answer{Status: status, Body: []byte(`{"ok":true}`), Reached: true}, nil
			},
		}
		compare := func(_ context.Context, _ Operation, left, right Answer) (string, error) {
			if left.Status != right.Status || !bytes.Equal(left.Body, right.Body) {
				return "different answers", nil
			}
			return "", nil
		}
		return Exercise(t.Context(), fixture, compare)
	}
	if mismatches, err := run(false); err != nil || len(mismatches) != 0 {
		t.Fatalf("an accurate anyOf handler: mismatches=%v error=%v", mismatches, err)
	}
	mismatches, err := run(true)
	if err != nil {
		t.Fatal(err)
	}
	contentMismatch, fileMismatch := false, false
	for _, mismatch := range mismatches {
		if mismatch.Problem != "required deletion accepted" {
			continue
		}
		contentMismatch = contentMismatch || mismatch.Pointer == "/body/content"
		fileMismatch = fileMismatch || mismatch.Pointer == "/body/file"
	}
	if !contentMismatch || !fileMismatch {
		t.Fatalf("accepting neither alternative must fail both invalid deletions: %v", mismatches)
	}
}
