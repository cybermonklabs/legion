package mentions

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func goMarksOf(windows []Window) []*Marks {
	marks := make([]*Marks, len(windows))
	for index, window := range windows {
		marks[index] = &Marks{Code: text.CodeRanges(window.Text), Links: LinkRanges(window.Text)}
	}
	return marks
}

func TestHeadsCutsWhatHeadRefsCutsWhereTheReadersAgree(t *testing.T) {
	raw, err := os.ReadFile("../testdata/head-refs.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []headRefsRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	rounds := map[int]int{}
	for _, row := range rows {
		for _, piece := range []bool{false, true} {
			for _, value := range []string{row.Text, text.ByteOrderMark + row.Text} {
				cut := Cut{Text: value, Limit: row.Limit, Ellipsis: row.Ellipsis, Piece: piece}
				asked := 0
				head := Heads([]Cut{cut}, text.NewOrigins(row.Origin), MarksReader{Name: t.Name(), Read: func(windows []Window) []*Marks {
					asked++
					return goMarksOf(windows)
				}})[0]
				rounds[asked]++
				if want := cut.Head(text.NewOrigins(row.Origin)); head != want {
					t.Errorf("%s (a piece: %t) after %d rounds: %.200q, want %.200q", row.Name, piece, asked, head, want)
				}
			}
		}
	}
	t.Logf("cuts by how often each asked: %v", rounds)
	if rounds[1] == 0 || rounds[2] == 0 {
		t.Fatalf("the table's cuts asked %v times, want some that ask once and some that ask twice", rounds)
	}
}

func TestHeadsAsksForAllCutsTogetherAndKeepsTheirHeads(t *testing.T) {
	lead := strings.Repeat("x", 151) + " "
	link := "[the spec](dispatch://CORE-1/spec) agrees"
	cuts := []Cut{
		{Text: "It fits.", Limit: 160, Ellipsis: "…"},
		{Text: lead + "no sign of Markdown stands in this one", Limit: 160, Ellipsis: "…"},
		{Text: lead + link, Limit: 160, Ellipsis: "…"},
		{Text: lead + "`CORE-1 and` more of it", Limit: 160, Ellipsis: "…"},
		{Text: lead + link, Limit: 160, Ellipsis: "…", Piece: true},
	}
	rounds := [][]Window{}
	reader := MarksReader{Name: t.Name(), Read: func(windows []Window) []*Marks {
		rounds = append(rounds, windows)
		return goMarksOf(windows)
	}}
	heads := Heads(cuts, text.Origins{}, reader)
	short := strings.Repeat("x", 151) + "…"
	for index, want := range []string{"It fits.", lead + "no sign…", short, short, short} {
		if heads[index] != want {
			t.Errorf("head %d is %q, want %q", index, heads[index], want)
		}
	}
	if len(rounds) == 0 || len(rounds) > 2 {
		t.Fatalf("Heads asked %d times for five cuts, want once, or twice where a cut moved", len(rounds))
	}
	for _, want := range []Window{{Text: cuts[2].Text}, {Text: cuts[3].Text}, {Text: cuts[4].Text, Piece: true}} {
		if !containsWindow(rounds[0], want) {
			t.Errorf("the first round asks for %+v, want %+v among them", rounds[0], want)
		}
	}
	asked := len(rounds)
	if again := Heads(cuts, text.Origins{}, reader); strings.Join(again, "|") != strings.Join(heads, "|") || len(rounds) != asked {
		t.Errorf("cut again the heads are %q after %d more rounds, want %q and none", again, len(rounds)-asked, heads)
	}
}

func containsWindow(windows []Window, want Window) bool {
	for _, window := range windows {
		if window == want {
			return true
		}
	}
	return false
}

func TestHeadsCutsByLengthWithoutAnAnswerAndKeepsNothing(t *testing.T) {
	lead := strings.Repeat("x", 151) + " "
	cut := Cut{Text: lead + "[the spec](dispatch://CORE-1/spec) agrees", Limit: 160, Ellipsis: "…"}
	byLength := lead + "[the sp…"
	reader := MarksReader{Name: t.Name(), Read: func(windows []Window) []*Marks { return make([]*Marks, len(windows)) }}
	if head := Heads([]Cut{cut}, text.Origins{}, reader)[0]; head != byLength {
		t.Errorf("without an answer the head is %q, want %q", head, byLength)
	}
	reader.Read = func(windows []Window) []*Marks {
		marks := make([]*Marks, len(windows))
		for index := range marks {
			marks[index] = &Marks{}
		}
		return marks
	}
	if head := Heads([]Cut{cut}, text.Origins{}, reader)[0]; head != byLength {
		t.Errorf("where the reader finds no link the head is %q, want %q", head, byLength)
	}
	reader = MarksReader{Name: t.Name() + " with links", Read: goMarksOf}
	if head, want := Heads([]Cut{cut}, text.Origins{}, reader)[0], strings.Repeat("x", 151)+"…"; head != want {
		t.Errorf("another reader, which finds the link, gives %q, want %q", head, want)
	}
}
