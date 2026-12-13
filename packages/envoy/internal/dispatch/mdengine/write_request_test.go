//go:build cgo

package mdengine

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// The direct request path must preserve the bytes of the former json.Marshal path, which the
// engine's dispatch and its cache keys read. Each corpus fixture's document runs with a ceiling
// absent, positive, negative and at the int limit, and both operations that carry a document.
// Pretty-printed input and compact input, HTML and JavaScript-unsafe characters, invalid UTF-8,
// nil RawMessage, and invalid JSON exercise the validation and encoding path as well.
func TestWriteRequestBytesEqualJSONMarshal(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "pmdoc", "testdata", "fixtures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name string          `json:"name"`
		Doc  json.RawMessage `json:"pm_json"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("no corpus fixture documents")
	}
	docs := make(map[string]json.RawMessage, len(fixtures)*2)
	for _, fixture := range fixtures {
		docs[fixture.Name] = fixture.Doc
		var compact bytes.Buffer
		if err := json.Compact(&compact, fixture.Doc); err != nil {
			t.Fatal(err)
		}
		docs[fixture.Name+"/compact"] = compact.Bytes()
	}
	for name, doc := range map[string]json.RawMessage{
		"nil": nil, "null": []byte("null"), "empty": {}, "truncated": []byte(`{"x":`),
		"whitespace": []byte(" \n{\"x\": 1}\t"), "HTML": []byte(`{"x":"<>&"}`),
		"line separators": []byte("{\"x\":\"\u2028\u2029\"}"), "invalid UTF-8": []byte("{\"x\":\"\xff\"}"),
		"escaped quote": []byte(`{"x":"a\\\" b","q":"\\"}`),
	} {
		docs[name] = doc
	}
	for name, doc := range docs {
		for _, op := range []string{"write", "tableCodePipes"} {
			for _, ceiling := range []int{0, 1, 11 << 20, -1, math.MaxInt} {
				r := writeRequest{Op: op, Doc: doc, Ceiling: ceiling}
				got, err := r.marshal()
				want, wantErr := json.Marshal(r)
				if (err == nil) != (wantErr == nil) {
					t.Fatalf("%s %s ceiling %d: error %v, json.Marshal %v", name, op, ceiling, err, wantErr)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("%s %s ceiling %d:\n got %s\nwant %s", name, op, ceiling, got, want)
				}
			}
		}
	}
}
