package requiredmembers

import (
	"encoding/json"
	"testing"
)

func TestOptionalBodyKeepsAbsenceSeparateFromAnEmptyObject(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items":{"post":{"requestBody":{"content":{"application/json":{"schema":{"type":"object","required":["name"],"properties":{"name":{"type":"string"}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Body: json.RawMessage(`{"name":"seed"}`)})
	if err != nil {
		t.Fatal(err)
	}
	absent, present := false, false
	for _, form := range forms {
		if form.Name == "absent body" {
			absent = true
			if len(form.Sample.Body) != 0 || form.Sample.Type != "" {
				t.Fatalf("absent body is encoded as %q (%s)", form.Sample.Body, form.Sample.Type)
			}
		} else {
			present = true
			var fields map[string]any
			if err := json.Unmarshal(form.Sample.Body, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["name"] != "seed" {
				t.Fatalf("present body = %s", form.Sample.Body)
			}
		}
	}
	if !absent || !present {
		t.Fatalf("body forms: absent=%t present=%t", absent, present)
	}
}

func TestRequiredBodyDeletionKeepsItsMediaType(t *testing.T) {
	t.Parallel()
	operations, err := Read([]byte(`{"paths":{"/api/v2/items":{"post":{"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object","required":["name"],"properties":{"name":{"type":"string"}}}}}}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	forms, err := operations[0].Forms(Sample{Type: "application/json", Body: json.RawMessage(`{"name":"seed"}`)})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			if mutation.Kind != Missing || mutation.Pointer != "/body" {
				continue
			}
			found = true
			if len(mutation.Sample.Body) != 0 || mutation.Sample.Type != form.Sample.Type {
				t.Fatalf("body deletion changed its media type: got %q, want %q", mutation.Sample.Type, form.Sample.Type)
			}
		}
	}
	if !found {
		t.Fatal("the required body has no deletion request")
	}
}
