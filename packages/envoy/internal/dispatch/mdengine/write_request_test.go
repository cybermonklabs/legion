//go:build cgo

package mdengine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// RawMessage validation, whitespace, escaping and omitted zero bounds are observable parts of
// the request encoding, even when the document's parsed value is unchanged.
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
		"escaped quote":     []byte(`{"x":"a\\\" b","q":"\\"}`),
		"raw lexical forms": []byte(`{"n":1.00e+02,"s":"\u0041\/","s":"second"}`),
	} {
		docs[name] = doc
	}
	for _, depth := range []int{9998, 9999, 10_000, 10_001} {
		docs["depth "+strconv.Itoa(depth)] = []byte(strings.Repeat("[", depth) + "0" + strings.Repeat("]", depth))
	}
	for name, doc := range docs {
		for _, op := range []string{"write", "tableCodePipes", "other\"op"} {
			for _, ceiling := range []int{0, 1, 11 << 20, -1, math.MinInt, math.MaxInt} {
				for _, capBytes := range []int{0, 1 << 20} {
					r := writeRequest{Op: op, Doc: doc, Ceiling: ceiling, Cap: capBytes}
					got, err := r.marshal()
					want, wantErr := json.Marshal(r)
					if (err == nil) != (wantErr == nil) {
						t.Fatalf("%s %s ceiling %d cap %d: error %v, json.Marshal %v", name, op, ceiling, capBytes, err, wantErr)
					}
					if !bytes.Equal(got, want) {
						t.Fatalf("%s %s ceiling %d cap %d:\n got %s\nwant %s", name, op, ceiling, capBytes, got, want)
					}
				}
			}
		}
	}
}

func TestWritesRefuseInvalidJSONBeforeCallingTheEngine(t *testing.T) {
	f := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, f.Schema)
	ctx := context.Background()
	for _, doc := range []json.RawMessage{{}, []byte(`{"type":`), []byte(`{"type":"doc"} trailing`)} {
		for _, op := range []string{"write", "writeWithin", "tableCodePipes"} {
			var err error
			switch op {
			case "write":
				_, err = engine.Write(ctx, doc)
			case "writeWithin":
				_, err = engine.WriteWithin(ctx, doc, WriteLimits{Ceiling: 20, Cap: 10})
			case "tableCodePipes":
				_, err = engine.TableCodePipes(ctx, doc)
			}
			var syntax *json.SyntaxError
			if !errors.As(err, &syntax) {
				t.Errorf("%s(%q) = %v, want a JSON syntax error", op, doc, err)
			}
		}
	}
	expectFirstCall(t, engine, f)
}
