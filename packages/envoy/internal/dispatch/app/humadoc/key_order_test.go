package humadoc

import (
	"encoding/json"
	"testing"
)

// TestAnEntryIsWrittenInTheRouteTablesBytes holds each kind of object of an operation to the order
// of keys and the escapes that the route table's emitter writes.
func TestAnEntryIsWrittenInTheRouteTablesBytes(t *testing.T) {
	t.Parallel()
	const entry = `{"description":"Read \u003cof\u003e a person \u0026 a team.","operationId":"getApiV1Notes",` +
		`"parameters":[{"name":"key","in":"path","description":"The key.","required":true,"schema":{"default":1,"description":"A key.","name":"k","type":"string"},"x-comma-list":true}],` +
		`"requestBody":{"description":"A note.","content":{"application/json":{"schema":{"type":"object"}}},"required":true},` +
		`"responses":{"default":{"description":"Refused."},` +
		`"200":{"description":"OK","headers":{"ETag":{"style":"simple","description":"The tag.","schema":{"type":"string"}}},"content":{"application/json":{},"text/html":{}}},` +
		`"404":{"description":"None."}},` +
		`"x-auth":{"in":"header","name":"Authorization"},"x-test-hook":true}`
	var value any
	if err := json.Unmarshal([]byte(entry), &value); err != nil {
		t.Fatal(err)
	}
	written, err := encodeEntry("", value)
	if err != nil || string(written) != entry {
		t.Errorf("the entry is written as\n%s, %v\nwant\n%s", written, err, entry)
	}
}
