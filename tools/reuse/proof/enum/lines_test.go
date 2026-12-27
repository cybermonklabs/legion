package enum

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reuse/internal/fields"
)

func lineAlphabet() []string {
	alphabet := strings.Split(delimiters+escapes+"#a0b\x00\ré\ufffd\u2028", "")
	return append(alphabet, "\xff", "\xfe", "\xef")
}

func shortStrings(longest int) []string {
	all, grown := []string{""}, []string{""}
	for range longest {
		var next []string
		for _, text := range grown {
			for _, character := range lineAlphabet() {
				next = append(next, text+character)
			}
		}
		all, grown = append(all, next...), next
	}
	return append(all, absentAnswer, presentAnswer+absentAnswer, "%bff")
}

type lineFixture struct {
	walker *Walker
	seen   map[string]string
}

func newLineFixture(t *testing.T) *lineFixture {
	t.Helper()
	walker, err := New()
	if err != nil {
		t.Fatalf("the records of the bound: %v", err)
	}
	return &lineFixture{walker: walker, seen: map[string]string{}}
}

func (f *lineFixture) hold(t *testing.T, world reuse.AnswerMap, records ...reuse.Record) {
	t.Helper()
	req := reuse.Request{
		Unit: asked(reuse.UnitModuleBuild), Records: reuse.RecordSetOf(records...),
		Answers: world, Trust: reuse.TrustedWriters{trustedWriter},
	}
	line := f.walker.Line(req)
	input, err := readLine(line)
	if err == nil {
		err = f.walker.matches(input, req)
	}
	if err != nil {
		t.Fatalf("the line %q does not read back into the input it was rendered from: %v", line, err)
	}
	text := fields.Text(req)
	if other, taken := f.seen[line]; taken && other != text {
		t.Fatalf("two inputs render the one line %q:\n%s\n%s", line, other, text)
	}
	f.seen[line] = text
}

func builtRecord(result reuse.Result, complete bool, reads ...reuse.Read) reuse.Record {
	return reuse.NewRecord(asked(reuse.UnitModuleBuild), result, "run", "commit", trustedWriter, reads, complete)
}

// TestNoTwoInputsRenderOneLine gives the renderer every string of up to two characters, over the
// characters the form gives a meaning, in each place of a line that holds a value of the request,
// and every two strings of up to one character in each two places that stand next to each other.
// Each line must read back, by a reader that shares no code with the renderer, into the input it
// was rendered from. So no two of these inputs share a line, and none of them is a value the walk
// of the bound holds.
func TestNoTwoInputsRenderOneLine(t *testing.T) {
	t.Parallel()
	f := newLineFixture(t)
	held := reuse.Answer{Hash: "h"}
	plain := reuse.Question{Kind: "k", Name: "n"}
	value := func(hash string) reuse.Result { return reuse.Result{Kind: reuse.ResultValue, Hash: hash} }
	for _, text := range shortStrings(2) {
		f.hold(t, reuse.AnswerMap{{Kind: text, Name: "n"}: held})
		f.hold(t, reuse.AnswerMap{{Kind: "k", Name: text}: {Hash: "other"}})
		f.hold(t, reuse.AnswerMap{{Kind: "world", Name: "n"}: {Hash: text}})
		if strings.ToValidUTF8(text, "") != text {
			continue
		}
		f.hold(t, nil, builtRecord(value("r"), true, reuse.Read{Question: reuse.Question{Kind: text, Name: "n"}, Answer: held}))
		f.hold(t, nil, builtRecord(value("r"), false, reuse.Read{Question: reuse.Question{Kind: "k", Name: text}, Answer: held}))
		f.hold(t, nil, builtRecord(value("s"), true, reuse.Read{Question: plain, Answer: reuse.Answer{Hash: text}}))
		f.hold(t, nil, builtRecord(value(text), true))
	}
	for _, first := range shortStrings(1) {
		for _, second := range shortStrings(1) {
			next := reuse.Question{Kind: second, Name: "two"}
			f.hold(t, reuse.AnswerMap{{Kind: first, Name: second}: {Hash: "pair"}})
			f.hold(t, reuse.AnswerMap{{Kind: "beside", Name: first}: {Hash: second}})
			f.hold(t, reuse.AnswerMap{{Kind: "a", Name: "one"}: {Hash: first}, next: {Absent: true}})
			if strings.ToValidUTF8(first+second, "") != first+second {
				continue
			}
			f.hold(t, nil, builtRecord(value("r"), true, reuse.Read{Question: reuse.Question{Kind: first, Name: second}, Answer: reuse.Answer{Hash: "pair"}}))
			f.hold(t, nil, builtRecord(value("r"), true, reuse.Read{Question: reuse.Question{Kind: "beside", Name: first}, Answer: reuse.Answer{Hash: second}}))
			f.hold(t, nil, builtRecord(value("r"), true, reuse.Read{Question: plain, Answer: reuse.Answer{Hash: first}}, reuse.Read{Question: next, Answer: held}))
			f.hold(t, nil, builtRecord(value(first), true, reuse.Read{Question: next, Answer: reuse.Answer{Absent: true}}))
			f.hold(t, nil, builtRecord(value("r"), true, reuse.Read{Question: plain, Answer: reuse.Answer{Hash: first}}), builtRecord(value(second), false))
		}
	}
	t.Logf("%d inputs, each on a line of its own", len(f.seen))
}

// TestALineThatIsNotInTheFormIsRefused holds the reader of a line to the form alone, so a renderer
// that writes a separator bare or an escape of its own is refused by it.
func TestALineThatIsNotInTheFormIsRefused(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{
		"no tab":                "k_n=#h",
		"two tabs":              "\t\t",
		"no answer":             "k_n\t",
		"no kind":               "n=#h\t",
		"an untagged hash":      "k_n=h\t",
		"a bare separator":      "k_n=#h_\t",
		"an escape of nothing":  "k_n=#%z\t",
		"an escape cut short":   "k_n=#h%\t",
		"a byte of no digits":   "k_n=#%bzz\t",
		"a question twice":      "k_n=#h,k_n=#i\t",
		"no completeness":       "\tvalue~r:",
		"another completeness":  "\t2:value~r:",
		"a result with no hash": "\t1:value:",
	} {
		if input, err := readLine(line); err == nil {
			t.Errorf("a line with %s, %q, reads as %+v", name, line, input)
		}
	}
}
