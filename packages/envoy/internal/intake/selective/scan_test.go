package selective

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

var scanSeeds = []string{
	``, ` `, `{}`, `null`, ` null \n`, `[]`, `[1e999]`, `"string"`, `1e999`, `true`,
	`{"unused":1e999}`, `{"unused":1e999,"unused":0}`, `{"unused":1e999,}`, `{"unused":-1e999}`,
	`{"n":1.7976931348623157e308}`, `{"n":1.7976931348623159e308}`, `{"n":1e-999}`, `{"n":0e9999}`,
	`{"n":9007199254740993}`, `{"n":9223372036854775808}`, `{"n":01}`, `{"n":-}`, `{"n":.1}`, `{"n":1.}`, `{"n":1e}`, `{"n":1e+}`,
	`{"s":"\uD800"}`, `{"s":"\uDC00"}`, `{"s":"\uD800\uDC00"}`, `{"s":"\uD800x"}`, `{"s":"\u0000"}`, `{"s":"\x00"}`, `{"s":"\'"}`, `{"s":"\u12xz"}`,
	"{\"s\":\"\x00\"}", "{\"s\":\"\xff\xfe\"}", `{"a":[]}`, `{"a":[{},null,[],true,false,0,"x"]}`, `{"a":1}x`, `{} {}`, `{"a":}`, `{"a" 1}`, `{,}`, `[1,]`, `{"a":1,}`,
}

func compareScan(t testing.TB, body []byte) {
	t.Helper()
	var full map[string]any
	want := json.Unmarshal(body, &full)
	got := Scan(body)
	if (got == nil) != (want == nil) {
		t.Fatalf("Scan(%q): %v; Unmarshal: %v", body, got, want)
	}
	for _, route := range []string{"github", "slack"} {
		_, err := Decode(body, route, "unknown")
		wantOK := want == nil
		if route == "slack" {
			wantOK = want == nil && full != nil
		}
		if (err == nil) != wantOK {
			t.Fatalf("Decode(%s): %v; Unmarshal: %v (nil=%t); body %q", route, err, want, full == nil, body)
		}
	}
}

func TestScanMatchesUnmarshal(t *testing.T) {
	t.Parallel()
	for _, seed := range scanSeeds {
		compareScan(t, []byte(seed))
	}
	for _, depth := range []int{9999, 10000, 10001} {
		compareScan(t, []byte(`{"x":`+strings.Repeat("[", depth-1)+"0"+strings.Repeat("]", depth-1)+"}"))
		compareScan(t, []byte(strings.Repeat(`{"x":`, depth)+"0"+strings.Repeat("}", depth)))
	}
	// Fuzz seeds are also plain test cases. Deterministic byte mutations exercise
	// validation independently of the pruning tables, including the skipped path.
	rng := rand.New(rand.NewPCG(19, 42))
	for range 5000 {
		source := []byte(scanSeeds[rng.IntN(len(scanSeeds))])
		if len(source) == 0 {
			source = []byte("{}")
		}
		switch rng.IntN(3) {
		case 0:
			source[rng.IntN(len(source))] = byte(rng.IntN(256))
		case 1:
			source = source[:rng.IntN(len(source))]
		case 2:
			source = append(source, byte(rng.IntN(256)))
		}
		compareScan(t, source)
	}
}

func FuzzScanMatchesUnmarshal(f *testing.F) {
	for _, seed := range scanSeeds {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) { compareScan(t, body) })
}

func TestScanDoesNotAllocatePerToken(t *testing.T) {
	// Not parallel: AllocsPerRun changes GOMAXPROCS for its measurement window.
	for _, entry := range []string{`{"":0}`, `{"":1e0}`, `{"":1.00000000000000000000000000000000000000000000e0}`} {
		body := []byte(`{"k":[` + strings.TrimSuffix(strings.Repeat(entry+",", 10000), ",") + "]}")
		if allocs := testing.AllocsPerRun(3, func() {
			if err := Scan(body); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("Scan allocated %g times for %s", allocs, entry)
		}
	}
}

func TestPruningPreservesConsumedTypesAndDuplicates(t *testing.T) {
	t.Parallel()
	body := []byte(`{"action":"opened","repository":{"full_name":"a/b","unused":[{},{}]},"pull_request":{"number":"42","head":{"sha":"abc"},"stack":{"number":{"k":[1,true,"x"]}}},"commits":[{},null,[],"x",7]}`)
	full := map[string]any{}
	if err := json.Unmarshal(body, &full); err != nil {
		t.Fatal(err)
	}
	got, err := Decode(body, "github", "pull_request")
	if err != nil {
		t.Fatal(err)
	}
	stack := got["pull_request"].(map[string]any)["stack"]
	if !reflect.DeepEqual(stack, full["pull_request"].(map[string]any)["stack"]) {
		t.Fatalf("numeric fallback changed: %#v", stack)
	}
	if _, ok := got["repository"].(map[string]any)["unused"]; ok {
		t.Fatal("kept unused subtree")
	}
	push, err := Decode(body, "github", "push")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(push["commits"], []any{nil, nil, nil, nil, nil}) {
		t.Fatalf("commits: %#v", push["commits"])
	}
	for _, body := range []string{
		`{"pull_request":{"title":"first"},"pull_request":null}`,
		`{"pull_request":{"title":"first"},"pull_request":17}`,
		`{"pull_request":{"title":"first"},"pull_request":{"number":2}}`,
		`{"action":"old","\u0061ction":"new"}`,
	} {
		got, err := Decode([]byte(body), "github", "pull_request")
		if err != nil {
			t.Fatal(err)
		}
		var full map[string]any
		_ = json.Unmarshal([]byte(body), &full)
		if p, ok := got["pull_request"].(map[string]any); ok {
			if _, exists := p["title"]; exists {
				t.Fatal("earlier duplicate survived")
			}
		}
		if bytes.Contains([]byte(body), []byte("u0061")) && got["action"] != full["action"] {
			t.Fatalf("escaped key changed: %#v", got)
		}
	}
}

func TestIterativeDecodeHandlesDeepNestingAndTreeSemantics(t *testing.T) {
	t.Parallel()
	// 4,500 alternating object/array pairs (depth 9,004 <= maxDepth 10,000) with a display leaf
	// and a discarded duplicate key overwriting a prior container.
	const depth = 4500
	var sb bytes.Buffer
	sb.WriteString(`{"type":"event_callback","event":{"type":"message","blocks":[`)
	for range depth {
		sb.WriteString(`{"a":[`)
	}
	sb.WriteString(`{"text":"hello","drop":"ignored","k":{"nested":1},"k":42}`)
	for range depth {
		sb.WriteString(`]}`)
	}
	sb.WriteString(`]}}`)
	got, err := Decode(sb.Bytes(), "slack", "")
	if err != nil {
		t.Fatalf("deep Slack decode failed: %v", err)
	}
	cur := got["event"].(map[string]any)["blocks"].([]any)[0]
	for range depth {
		cur = cur.(map[string]any)["a"].([]any)[0]
	}
	leaf := cur.(map[string]any)
	if leaf["text"] != "hello" {
		t.Fatalf("leaf text = %#v, want hello", leaf["text"])
	}
	if _, ok := leaf["drop"]; ok {
		t.Fatalf("non-display string retained: %#v", leaf)
	}
	if _, ok := leaf["k"]; ok {
		t.Fatalf("discarded last duplicate did not erase prior container: %#v", leaf)
	}

	// 5,000-deep complete-node subtree (pull_request_review_comment comment.line*).
	var gb bytes.Buffer
	gb.WriteString(`{"action":"created","comment":{"line":`)
	for range depth {
		gb.WriteString(`[`)
	}
	gb.WriteString(`{"v":true}`)
	for range depth {
		gb.WriteString(`]`)
	}
	gb.WriteString(`}}`)
	ggot, err := Decode(gb.Bytes(), "github", "pull_request_review_comment")
	if err != nil {
		t.Fatalf("deep complete-node decode failed: %v", err)
	}
	gcur := ggot["comment"].(map[string]any)["line"]
	for range depth {
		gcur = gcur.([]any)[0]
	}
	if gcur.(map[string]any)["v"] != true {
		t.Fatalf("deep complete-node leaf = %#v, want true", gcur)
	}
}
