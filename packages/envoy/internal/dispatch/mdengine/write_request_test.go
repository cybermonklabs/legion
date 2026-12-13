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
		for _, op := range []string{"write", "writeWithin", "writeWithCodeFence", "tableCodePipes"} {
			var err error
			switch op {
			case "write":
				_, err = engine.Write(ctx, doc)
			case "writeWithin":
				_, err = engine.WriteWithin(ctx, doc, WriteLimits{Ceiling: 20, Cap: 10})
			case "writeWithCodeFence":
				_, err = engine.WriteWithCodeFence(ctx, doc, 2)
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

func TestWriteCodeFenceRequestBytesEqualJSONMarshal(t *testing.T) {
	for _, doc := range []json.RawMessage{[]byte(`{"type":"doc"}`), []byte(" {\"type\": \"doc\"}\n")} {
		for _, width := range []int{0, 1, 2, -1, math.MaxInt} {
			request := writeRequest{Op: "write", Doc: doc, InlineCodeFenceWidth: width}
			got, err := request.marshal()
			want, wantErr := json.Marshal(request)
			if (err == nil) != (wantErr == nil) || !bytes.Equal(got, want) {
				t.Fatalf("fence width %d: got %s, %v; want %s, %v", width, got, err, want, wantErr)
			}
		}
	}
}

func TestWriteWithCodeFenceKeepsCodeValueAndBoundaries(t *testing.T) {
	fixture := readFixture(t)
	engine := startEngine(t, Config{Instances: 1}, fixture.Schema)
	ctx := context.Background()
	policy := ReadPolicy{SoftBreaks: SoftBreaksSpace, RawHTML: RawHTMLRefuse, TypedBlocks: TypedBlocksNone}
	for _, row := range []struct {
		name, value, written string
		width                int
	}{
		{"original fence", "abcde", "``abcde``\n", 2},
		{"invalid preference", "ab`cd", "``ab`cd``\n", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","marks":[{"type":"inlineCode"}],"text":` + strconv.Quote(row.value) + `}]}]}`)
			got, err := engine.WriteWithCodeFence(ctx, doc, row.width)
			if err != nil {
				t.Fatal(err)
			}
			if got.Markdown != row.written {
				t.Fatalf("write = %q, want %q", got.Markdown, row.written)
			}
			read, err := engine.Read(ctx, got.Markdown, policy, true)
			if err != nil {
				t.Fatal(err)
			}
			var tree struct {
				Content []struct {
					Content []struct {
						Type, Text string
						Marks      []struct{ Type string }
					}
				}
			}
			if err := json.Unmarshal(read.Doc, &tree); err != nil {
				t.Fatal(err)
			}
			if len(tree.Content) != 1 || len(tree.Content[0].Content) != 1 {
				t.Fatalf("read back %s, want one code text", read.Doc)
			}
			value := tree.Content[0].Content[0]
			if value.Type != "text" || value.Text != row.value || len(value.Marks) != 1 || value.Marks[0].Type != "inlineCode" {
				t.Fatalf("read back %s, want code %q", read.Doc, row.value)
			}
			if read.Syntax == nil || len(read.Syntax.Children) != 1 || len(read.Syntax.Children[0].Children) != 1 {
				t.Fatalf("read back syntax %+v, want one code span", read.Syntax)
			}
			span := read.Syntax.Children[0].Children[0]
			if span.Type != "inlineCode" || span.From != 0 || span.To != len(row.written)-1 {
				t.Fatalf("read back syntax %+v, want one whole code span", span)
			}
		})
	}
}
