package editorcode_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type engine struct {
	refuses  error
	installs []string
	requests []string
	answer   func(request string) (string, error)
}

func (e *engine) Install(schema []byte) error {
	e.installs = append(e.installs, string(schema))
	return e.refuses
}

func (e *engine) Call(_ context.Context, request []byte) (string, error) {
	e.requests = append(e.requests, string(request))
	return e.answer(string(request))
}

func answering(answer string) *engine {
	return &engine{answer: func(string) (string, error) { return answer, nil }}
}

func codecOf(engine *engine) doctext.Codec { return editorcode.New(engine, pmdoc.ServedSchema) }

func stored(markdown string) doctext.Piece {
	return doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Inside}
}

func sent(markdown string) doctext.Piece {
	return doctext.Piece{Markdown: markdown, Source: doctext.Sent, Place: doctext.Inside}
}

const (
	counts    = `"counts":{"elements":4,"nodes":2,"cells":0}`
	paragraph = `{"type":"paragraph","content":[{"type":"text","text":"hi"}]}`
	source    = `"source":[{"path":"0","type":"paragraph","id":null,"from":0,"to":2}]`
	facts     = `"starts":[0],"links":false,` + counts + `,` + source + `,"broken":[]`
	answered  = `{"kind":"answered","blocks":[` + paragraph + `],` + facts + `}`
	nothing   = `"blocks":[],"starts":[],"links":false,` + counts + `,"source":[],"broken":[]`
	written   = `{"kind":"written","markdown":"hi\n","starts":[0],"offsets":[],"same":true,` + counts + `}`
)

func readings(readings ...string) string {
	return `{"readings":[` + strings.Join(readings, ",") + `]}`
}

func writings(writings ...string) string {
	return `{"writings":[` + strings.Join(writings, ",") + `]}`
}

func hi() []*pmdoc.Node {
	return []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "hi"}}}}
}

func TestEachEngineErrorIsNoAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		given, want error
	}{
		{editorengine.ErrCPULimit, doctext.ErrLimit},
		{editorengine.ErrMemoryLimit, doctext.ErrLimit},
		{fmt.Errorf("%w: 17 bytes", editorengine.ErrRequestLimit), doctext.ErrLimit},
		{editorengine.ErrClosed, doctext.ErrUnavailable},
		{editorengine.ErrUnavailable, doctext.ErrUnavailable},
		{errors.New("anything else"), doctext.ErrUnavailable},
	} {
		failing := &engine{answer: func(string) (string, error) { return "", row.given }}
		for name, err := range everyMethod(t.Context(), codecOf(failing)) {
			if !errors.Is(err, row.want) || !errors.Is(err, row.given) || !errors.Is(err, doctext.ErrNoAnswer) {
				t.Errorf("%s: the engine's %q gives %v, want %v", name, row.given, err, row.want)
			}
		}
	}
	for name, err := range everyMethod(t.Context(), codecOf(&engine{refuses: errors.New("no schema")})) {
		if !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("%s: an engine that takes no schema gives %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := &engine{answer: func(string) (string, error) { cancel(); return "", context.Canceled }}
	for name, err := range everyMethod(ctx, codecOf(stopped)) {
		if !errors.Is(err, context.Canceled) || errors.Is(err, doctext.ErrNoAnswer) {
			t.Errorf("%s: an ended context gives %v", name, err)
		}
	}
}

func everyMethod(ctx context.Context, codec doctext.Codec) map[string]error {
	_, read := codec.Read(ctx, []doctext.Piece{stored("hi")})
	_, write := codec.Write(ctx, []doctext.Run{{Blocks: hi(), Place: doctext.Inside}})
	editor, _ := codec.Editor()
	_, edit := editor.Edit(ctx, []byte(`{}`))
	return map[string]error{"Read": read, "Write": write, "Edit": edit}
}

func TestAnAnswerForAnotherNumberOfPiecesIsNoAnswer(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{readings(), readings(answered, answered), `{}`, writings(written)} {
		if got, err := codecOf(answering(answer)).Read(t.Context(), []doctext.Piece{stored("hi")}); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("one piece answered with %s gives %v, %v", answer, got, err)
		}
	}
	run := doctext.Run{Blocks: hi(), Place: doctext.Inside}
	for _, answer := range []string{writings(written), readings(answered, answered)} {
		if got, err := codecOf(answering(answer)).Write(t.Context(), []doctext.Run{run, run}); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("two runs answered with %s give %v, %v", answer, got, err)
		}
	}
}

func TestAMalformedAnswerIsNoAnswer(t *testing.T) {
	t.Parallel()
	change := func(given, old, now string) string {
		if !strings.Contains(given, old) {
			t.Fatalf("%s does not hold %s", given, old)
		}
		return strings.Replace(given, old, now, 1)
	}
	html := `"refused":{"kind":"html","reason":"block HTML is not accepted by Proof"}`
	for name, reading := range map[string]string{
		"no JSON":                            `{`,
		"an unknown field":                   change(answered, `"links"`, `"more":1,"links"`),
		"an unknown kind":                    change(answered, `"answered"`, `"read"`),
		"an answer with a refusal":           change(answered, `"links"`, html+`,"links"`),
		"a refusal without one":              change(answered, `"answered"`, `"refused"`),
		"a refusal with a text":              `{"kind":"refused",` + nothing + `,` + html + `,"written":` + written + `}`,
		"a refusal of an unknown kind":       `{"kind":"refused",` + nothing + `,` + change(html, `"html"`, `"page"`) + `}`,
		"a refusal of a row without the row": `{"kind":"refused",` + nothing + `,` + change(html, `"html"`, `"row"`) + `}`,
		"a text that nobody asked for":       change(answered, `"links"`, `"written":`+written+`,"links"`),
		"a start past the end":               change(answered, `"starts":[0]`, `"starts":[3]`),
		"two starts":                         change(answered, `"starts":[0]`, `"starts":[0,1]`),
		"a place past the end":               change(answered, `"to":2`, `"to":3`),
		"a place that ends before it starts": change(answered, `"from":0,"to":2`, `"from":2,"to":1`),
		"no counts":                          change(answered, counts+`,`, ``),
		"negative counts":                    change(answered, `"cells":0`, `"cells":-1`),
		"an unknown block":                   change(answered, `{"type":"paragraph"`, `{"type":"page"`),
		"a problem of the editor's code":     "",
	} {
		answer := readings(reading)
		if reading == "" {
			answer = `{"error":{"message":"undefined is not a function","stack":"at call"}}`
		}
		if got, err := codecOf(answering(answer)).Read(t.Context(), []doctext.Piece{stored("hi")}); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if got, err := codecOf(answering(readings(change(answered, `"starts":[0]`, `"starts":[1]`)))).Read(t.Context(), []doctext.Piece{stored("\u00e9")}); !errors.Is(err, doctext.ErrUnavailable) {
		t.Errorf("a start inside a letter: %+v, %v", got, err)
	}
	callout := `{"kind":"answered","blocks":[{"type":"callout","attrs":{"kind":"note"},"content":[` + paragraph + `]}],` +
		change(facts, source, `"source":[{"path":"0","type":"callout","id":null,"from":0,"to":2,"attributes":{"kind":"note"}}]`) + `}`
	asked := stored("hi")
	asked.WriteBack = true
	for name, row := range map[string]struct {
		reading string
		refused bool
	}{
		"no text for blocks that have one":   {answered, true},
		"no text for a typed block, no id":   {callout, false},
		"a text for a typed block, no id":    {change(callout, `"links"`, `"written":`+written+`,"links"`), true},
		"the text that the caller asked for": {change(answered, `"links"`, `"written":`+written+`,"links"`), false},
	} {
		got, err := codecOf(answering(readings(row.reading))).Read(t.Context(), []doctext.Piece{asked})
		if errors.Is(err, doctext.ErrUnavailable) != row.refused || !row.refused && (err != nil || got[0].Refused != nil) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	for name, writing := range map[string]string{
		"a text that reads back otherwise without a reason": change(written, `true`, `false`),
		"a text that reads back as the same and does not":   change(written, `true`, `true,"misread":"words"`),
		"a refusal with a text":                             change(written, `"written"`, `"refused","reason":"words"`),
		"no starts":                                         change(written, `"starts":[0]`, `"starts":[]`),
		"an offset past the end":                            change(written, `"offsets":[]`, `"offsets":[{"id":"p1","type":"paragraph","from":0,"to":4}]`),
		"a typed block that the run does not hold":          change(written, `"offsets":[]`, `"offsets":[{"id":"c1","type":"callout","from":0,"to":2}]`),
		"no counts": change(written, `,`+counts, ``),
	} {
		if got, err := codecOf(answering(writings(writing))).Write(t.Context(), []doctext.Run{{Blocks: hi(), Place: doctext.Inside}}); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestAnUnknownAttributeIsNoAnswer(t *testing.T) {
	t.Parallel()
	read := func(block string) error {
		answer := strings.Replace(answered, paragraph, block, 1)
		_, err := codecOf(answering(readings(answer))).Read(t.Context(), []doctext.Piece{stored("hi")})
		return err
	}
	for _, block := range []string{
		`{"type":"paragraph","attrs":{"color":"red"}}`,
		`{"type":"paragraph","content":[{"type":"text","text":"hi","marks":[{"type":"strong","attrs":{"color":"red"}}]}]}`,
		`{"type":"blockquote","content":[{"type":"heading","attrs":{"level":2,"color":"red"}}]}`,
		`{"type":"paragraph","color":"red"}`,
	} {
		if err := read(block); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("%s: %v", block, err)
		}
	}
	for _, block := range []string{
		`{"type":"paragraph","attrs":{"color":null}}`,
		`{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"hi","marks":[{"type":"strong"},{"type":"emphasis"}]}]}`,
	} {
		if err := read(block); err != nil {
			t.Errorf("%s: %v", block, err)
		}
	}
}

func refusedWith(refusal string) string {
	return `{"kind":"refused",` + nothing + `,"refused":` + refusal + `}`
}

func TestEachKindOfRefusalHasItsErrorValue(t *testing.T) {
	t.Parallel()
	wide := "| a | b |\n| - | - |\n| 1 | 2 | 3 |\n"
	for _, row := range []struct {
		markdown, refusal string
		want              error
	}{
		{"<div>\n", `{"kind":"html","reason":"block HTML is not accepted by Proof"}`, pmdoc.ErrBlockHTML},
		{wide, `{"kind":"row","reason":"a table row","row":{"cells":3,"width":2,"opening":"| 1 | 2 | 3 |"}}`, pmdoc.ErrSchema},
		{":::note{#n1}\nhi\n:::\n", `{"kind":"typed","reason":"unknown","typed":{"name":"note","attributes":{},"line":1}}`, pmdoc.ErrUnknownElement},
		{":::callout{#c1 kind=\"note\" color=\"red\"}\nhi\n:::\n", `{"kind":"typed","reason":"unknown","typed":{"name":"callout","attributes":{"kind":"note","color":"red"},"line":1}}`, pmdoc.ErrUnknownElement},
		{"", `{"kind":"elements","reason":"this write's markdown makes more than 65536 elements"}`, pmdoc.ErrTooManyElements},
		{"", `{"kind":"cells","reason":"table padding: tables in this write would add 200001 cells (limit 200000)"}`, pmdoc.ErrTablePadding},
		{"", `{"kind":"schema","reason":"a footnote definition inside another footnote definition"}`, pmdoc.ErrSchema},
	} {
		for _, piece := range []doctext.Piece{stored(row.markdown), sent(row.markdown)} {
			read, err := codecOf(answering(readings(refusedWith(row.refusal)))).Read(t.Context(), []doctext.Piece{piece})
			if err != nil {
				t.Errorf("%s: %v", row.refusal, err)
				continue
			}
			if !errors.Is(read[0].Refused, row.want) {
				t.Errorf("%s: refused with %v, want %v", row.refusal, read[0].Refused, row.want)
			}
			if row.markdown == "" {
				continue
			}
			given, err := doctext.Go().Read(t.Context(), []doctext.Piece{piece})
			if err != nil || given[0].Refused == nil || given[0].Refused.Error() != read[0].Refused.Error() {
				t.Errorf("%s: refused with\n%v, want the words of the Go code,\n%v, %v", row.refusal, read[0].Refused, given[0].Refused, err)
			}
		}
	}
}

func TestARefusalKeepsItsErrorValue(t *testing.T) {
	t.Parallel()
	refused := refusedWith(`{"kind":"html","reason":"block HTML is not accepted by Proof: line 3, \"<div>\""}`)
	read, err := codecOf(answering(readings(answered, refused, answered))).Read(t.Context(), []doctext.Piece{stored("hi"), stored("<div>"), sent("hi")})
	if err != nil {
		t.Fatal(err)
	}
	if got := read[1].Refused; !errors.Is(got, pmdoc.ErrBlockHTML) || !strings.HasSuffix(got.Error(), `by Proof: line 3, "<div>"`) {
		t.Errorf("the refused piece gives %v", got)
	}
	if read[0].Refused != nil || len(read[0].Blocks) != 1 || read[2].Refused != nil || len(read[2].Blocks) != 1 {
		t.Errorf("the pieces beside it give %+v and %+v", read[0], read[2])
	}
	misread := strings.Replace(written, `true`, `false,"misread":"a list"`, 1)
	unreadable := strings.Replace(written, `true`, `false,"unreadable":"block HTML"`, 1)
	run := doctext.Run{Blocks: hi(), Place: doctext.Inside}
	wrote, err := codecOf(answering(writings(misread, unreadable, `{"kind":"refused","reason":"no block"}`))).Write(t.Context(), []doctext.Run{run, run, run})
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range []struct {
		err      error
		markdown string
	}{{pmdoc.ErrMisreadRendering, "hi\n"}, {pmdoc.ErrRenderingRefused, "hi\n"}, {pmdoc.ErrSchema, ""}} {
		if got := wrote[index]; got.Same || !errors.Is(got.Refused, want.err) || got.Markdown != want.markdown {
			t.Errorf("run %d gives %+v, want %q and %v", index, got, want.markdown, want.err)
		}
	}
}

func TestTheSchemasRulesRefuseWhatTheEditorTakes(t *testing.T) {
	t.Parallel()
	reading := `{"type":"reading","attrs":{"blockId":"r1"},"content":[` + paragraph + `]}`
	outside := `{"kind":"answered","blocks":[` + paragraph + `,` + reading + `],"starts":[0,4],"links":false,` + counts +
		`,"source":[{"path":"0","type":"paragraph","id":null,"from":0,"to":2},{"path":"1","type":"reading","id":"r1","from":4,"to":23,"attributes":{}},{"path":"1.0","type":"paragraph","id":null,"from":17,"to":19}],"broken":[]}`
	markdown := "hi\n\n:::reading{#r1}\nhi\n:::\n"
	given, err := doctext.Go().Read(t.Context(), []doctext.Piece{stored(markdown), sent(markdown)})
	if err != nil {
		t.Fatal(err)
	}
	inDecision := stored(markdown)
	inDecision.Parent = "decision"
	read, err := codecOf(answering(readings(outside, outside, outside))).Read(t.Context(), []doctext.Piece{stored(markdown), sent(markdown), inDecision})
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range given {
		if got := read[index]; got.Refused == nil || got.Refused.Error() != want.Refused.Error() || len(got.Blocks) != len(want.Blocks) {
			t.Errorf("a reading outside a decision gives %v and %d blocks, want %v and %d", got.Refused, len(got.Blocks), want.Refused, len(want.Blocks))
		}
	}
	if read[2].Refused != nil {
		t.Errorf("a reading in a decision: %v", read[2].Refused)
	}
}

func TestABlockThatTheSchemaRefusesLeavesTheOthersOfAStoredText(t *testing.T) {
	t.Parallel()
	callout := `{"type":"callout","attrs":{"blockId":"c1","kind":"note"},"content":[` + paragraph + `]}`
	item := `{"type":"list_item","content":[` + paragraph + `,` + callout + `]}`
	markdown := "- hi\n\n  :::callout{#c1 kind=\"none\"}\n  hi\n  :::\n\nhi\n"
	text := `{"kind":"answered","blocks":[{"type":"bullet_list","content":[` + item + `]},` + paragraph + `],"starts":[0,48],"links":false,` + counts +
		`,"source":[{"path":"0","type":"bullet_list","id":null,"from":0,"to":46},{"path":"0.0","type":"list_item","id":null,"from":0,"to":46},{"path":"0.0.0","type":"paragraph","id":null,"from":2,"to":4},` +
		`{"path":"0.0.1","type":"callout","id":"c1","from":8,"to":46,"attributes":{"kind":"none"}},{"path":"0.0.1.0","type":"paragraph","id":null,"from":38,"to":40},{"path":"1","type":"paragraph","id":null,"from":48,"to":50}],"broken":[]}`
	read, err := codecOf(answering(readings(text))).Read(t.Context(), []doctext.Piece{stored(markdown)})
	if err != nil {
		t.Fatal(err)
	}
	kept, err := pmdoc.EncodeBlocks(read[0].Blocks)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Count(string(kept), `"hi"`), 3; read[0].Refused == nil || got != want || strings.Contains(string(kept), "callout") {
		t.Errorf("the text keeps %s and is refused with %v; want its three paragraphs in a list and outside it", kept, read[0].Refused)
	}
	if fmt.Sprint(read[0].Starts) != "[0 48]" {
		t.Errorf("the kept blocks start at %v, want 0 and 48", read[0].Starts)
	}
}

func TestAQuoteStaysAroundWhatItHoldsBesideARefusedBlock(t *testing.T) {
	t.Parallel()
	callout := `{"type":"callout","attrs":{"blockId":"c1","kind":"note"},"content":[` + paragraph + `]}`
	markdown := "> hi\n>\n> :::callout{#c1 kind=\"none\"}\n> hi\n> :::\n"
	text := `{"kind":"answered","blocks":[{"type":"blockquote","content":[` + paragraph + `,` + callout + `]}],"starts":[0],"links":false,` + counts +
		`,"source":[{"path":"0","type":"blockquote","id":null,"from":0,"to":47},{"path":"0.0","type":"paragraph","id":null,"from":2,"to":4},` +
		`{"path":"0.1","type":"callout","id":"c1","from":9,"to":47,"attributes":{"kind":"none"}},{"path":"0.1.0","type":"paragraph","id":null,"from":39,"to":41}],"broken":[]}`
	read, err := codecOf(answering(readings(text))).Read(t.Context(), []doctext.Piece{stored(markdown)})
	if err != nil {
		t.Fatal(err)
	}
	given, err := doctext.Go().Read(t.Context(), []doctext.Piece{stored(markdown)})
	if err != nil {
		t.Fatal(err)
	}
	var shapes []string
	for _, reading := range []doctext.Reading{read[0], given[0]} {
		if reading.Refused == nil || len(reading.Blocks) != 1 {
			t.Fatalf("refused with %v, and %d blocks are kept; want a refusal and one block", reading.Refused, len(reading.Blocks))
		}
		shapes = append(shapes, fmt.Sprint(reading.Blocks[0].Type, " of ", len(reading.Blocks[0].Children)))
	}
	if shapes[0] != "blockquote of 2" || shapes[1] != shapes[0] {
		t.Errorf("the editor's code keeps a %s and the Go code a %s, want a blockquote of 2", shapes[0], shapes[1])
	}
}

func TestACallersFaultIsARefusalOfItsPiece(t *testing.T) {
	t.Parallel()
	asked := answering(readings(answered))
	read, err := codecOf(asked).Read(t.Context(), []doctext.Piece{{Markdown: "hi"}, sent("hi"), stored("\xff")})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(read[0].Refused, doctext.ErrRequest) || read[1].Refused != nil || !errors.Is(read[2].Refused, doctext.ErrRequest) {
		t.Errorf("the pieces give %v, %v and %v", read[0].Refused, read[1].Refused, read[2].Refused)
	}
	table := []*pmdoc.Node{{Type: "table"}}
	hollow := []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{nil}}}
	wrote, err := codecOf(answering(writings(written))).Write(t.Context(), []doctext.Run{{Blocks: table, Place: doctext.Inside}, {Blocks: hi(), Place: doctext.Inside}, {Blocks: hi()}, {Blocks: hi(), Before: hollow, Place: doctext.Inside}})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(wrote[0].Refused, pmdoc.ErrSchema) || !wrote[1].Same || !errors.Is(wrote[2].Refused, doctext.ErrRequest) || !errors.Is(wrote[3].Refused, pmdoc.ErrSchema) {
		t.Errorf("the runs give %v, %v, %v and %v", wrote[0].Refused, wrote[1].Refused, wrote[2].Refused, wrote[3].Refused)
	}
	none := answering(`{}`)
	if read, err := codecOf(none).Read(t.Context(), nil); err != nil || len(read) != 0 || len(none.requests) != 0 || len(none.installs) != 1 {
		t.Errorf("no piece gives %v, %v after %d requests and %d schemas", read, err, len(none.requests), len(none.installs))
	}
}

func TestACallRunsAgainWhereItsSchemaChanged(t *testing.T) {
	t.Parallel()
	served := pmdoc.ServedSchema()
	now := pmdoc.Schema{}
	changing := &engine{}
	changing.answer = func(string) (string, error) {
		if now == (pmdoc.Schema{}) {
			now = served
			return readings(strings.Replace(answered, `"hi"`, `"old"`, 1)), nil
		}
		return readings(answered), nil
	}
	codec := editorcode.New(changing, func() pmdoc.Schema { return now })
	read, err := codec.Read(t.Context(), []doctext.Piece{stored("hi")})
	if err != nil {
		t.Fatal(err)
	}
	if text := read[0].Blocks[0].Children[0].Text; text != "hi" || len(changing.requests) != 2 {
		t.Errorf("%d calls give the text %q, want the second call's, under the new schema", len(changing.requests), text)
	}
	if len(changing.installs) != 1 || changing.installs[0] != string(pmdoc.SchemaJSON()) {
		t.Errorf("the engine was given %d schemas, want the served one alone", len(changing.installs))
	}
	if _, err := codec.Read(t.Context(), []doctext.Piece{stored("hi")}); err != nil || len(changing.installs) != 1 {
		t.Errorf("a later call gives %v, and the engine %d schemas", err, len(changing.installs))
	}
}

func TestAnEditGoesThroughAsItIs(t *testing.T) {
	t.Parallel()
	request, answer := `{"op":"edit pieces","blocks":[1]}`, `{"parts":[{"same":true}]}`
	asked := answering(answer)
	codec := codecOf(asked)
	if codec.Writer() != doctext.EditorWriter {
		t.Errorf("the writer is %d", codec.Writer())
	}
	editor, ok := codec.Editor()
	if !ok {
		t.Fatal("the editor's code has no rules for an edit")
	}
	if got, err := editor.Edit(t.Context(), []byte(request)); err != nil || string(got) != answer || asked.requests[0] != request {
		t.Errorf("the edit %s gives %s, %v", asked.requests, got, err)
	}
}

func TestARequestHoldsWhatTheEditorsCodeTakes(t *testing.T) {
	t.Parallel()
	asked := answering(readings(strings.Replace(answered, `"links"`, `"written":`+written+`,"links"`, 1)))
	piece := doctext.Piece{Markdown: "hi", Source: doctext.Sent, Place: doctext.Inside, Parent: "decision", Footnotes: []string{"a"}, WriteBack: true}
	if _, err := codecOf(asked).Read(t.Context(), []doctext.Piece{piece}); err != nil {
		t.Fatal(err)
	}
	wrote := answering(writings(written))
	run := doctext.Run{Blocks: hi(), Place: doctext.Inside, Footnotes: []string{"a"}, Before: []*pmdoc.Node{{Type: "paragraph"}}}
	if _, err := codecOf(wrote).Write(t.Context(), []doctext.Run{run}); err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{
		asked.requests[0]: `{"op":"read-pieces","pieces":[{"markdown":"hi","source":"sent","place":"inside","footnotes":["a"],"writeBack":true}]}`,
		wrote.requests[0]: `{"op":"write-runs","runs":[{"blocks":[` + paragraph + `],"before":[{"type":"paragraph"}],"place":"inside","footnotes":["a"]}]}`,
	} {
		if !json.Valid([]byte(got)) || strings.TrimSpace(got) != want {
			t.Errorf("the request is\n%s, want\n%s", got, want)
		}
	}
}
