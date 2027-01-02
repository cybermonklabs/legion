import os
D=os.environ['TMPDIR']+'/x5/packages/envoy/internal/dispatch/'
def ed(p,*reps):
    s=open(D+p).read()
    for a,b in reps:
        assert s.count(a)==1,(p,a[:100],s.count(a)); s=s.replace(a,b)
    open(D+p,'w').write(s)
open(D+'text/mentions/heads_read_test.go','w').write('''package mentions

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
			t.Errorf("the first round asks for %q, want %+v among them", rounds[0], want)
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
''')
ed('text/mentions/BUILD.bazel',('        "heads_kept_test.go",\n','        "heads_kept_test.go",\n        "heads_read_test.go",\n'))
open(D+'doctext/display_test.go','w').write('''package doctext_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

var displayTestLimits = doctext.DisplayLimits{Calls: 2, Wait: time.Hour, Text: 1 << 20, Bytes: 1 << 20}

func linkAtTheCut(of string) (cut mentions.Cut, whole, byLength string) {
	words := strings.Repeat("x", 150-len(of)) + of
	return mentions.Cut{Text: words + " [the spec](dispatch://CORE-1/spec) agrees", Limit: 160, Ellipsis: "…"}, words + "…", words + " [the spe…"
}

func TestTheGoCodeShowsTextsWithoutATurn(t *testing.T) {
	cut, whole, _ := linkAtTheCut(t.Name())
	codec := doctexttest.Codec{PlacesFunc: func(context.Context, []doctext.Piece) ([]doctext.Places, error) {
		t.Error("the Go code was asked as a codec")
		return nil, doctext.ErrUnavailable
	}}
	for name, display := range map[string]*doctext.Display{"no Display": nil, "a Display with no turn": doctext.NewDisplay(codec, doctext.DisplayLimits{})} {
		if heads := display.ForAnswer().Heads(t.Context(), []mentions.Cut{cut}, text.Origins{}); !reflect.DeepEqual(heads, []string{whole}) {
			t.Errorf("%s: Heads = %q, want %q", name, heads, whole)
		}
	}
}

func TestAnAnswersTextsAreReadInOneCall(t *testing.T) {
	calls, places := 0, map[doctext.Place]int{}
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		calls++
		for _, piece := range pieces {
			places[piece.Place]++
		}
		return doctext.Go().Places(ctx, pieces)
	}}, displayTestLimits)
	first, firstWhole, _ := linkAtTheCut(t.Name() + "1")
	second, secondWhole, _ := linkAtTheCut(t.Name() + "2")
	second.Piece = true
	for range 2 {
		heads := display.ForAnswer().Heads(t.Context(), []mentions.Cut{first, second}, text.Origins{})
		if want := []string{firstWhole, secondWhole}; !reflect.DeepEqual(heads, want) {
			t.Fatalf("Heads = %q, want %q", heads, want)
		}
	}
	if calls != 1 {
		t.Errorf("two answers with the same two texts made %d calls, want 1", calls)
	}
	if places[doctext.Whole] == 0 || places[doctext.Inside] == 0 || len(places) != 2 {
		t.Errorf("the pieces stand in the places %v, want a whole text and a piece of one", places)
	}
}

func TestAnAnswerWithoutATurnIsCutByLengthAndAsksNoMore(t *testing.T) {
	hold, held := make(chan struct{}), make(chan struct{})
	calls := make(chan int, 8)
	limits := displayTestLimits
	limits.Calls, limits.Wait = 1, time.Millisecond
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		calls <- len(pieces)
		if len(calls) == 1 {
			close(held)
			<-hold
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return doctext.Go().Places(ctx, pieces)
	}}, limits)
	first, firstWhole, _ := linkAtTheCut(t.Name() + "1")
	second, secondWhole, secondByLength := linkAtTheCut(t.Name() + "2")
	ctx, leave := context.WithCancel(t.Context())
	done := make(chan []string)
	go func() { done <- display.ForAnswer().Heads(ctx, []mentions.Cut{first}, text.Origins{}) }()
	<-held
	late := display.ForAnswer()
	if heads := late.Heads(t.Context(), []mentions.Cut{second}, text.Origins{}); !reflect.DeepEqual(heads, []string{secondByLength}) {
		t.Errorf("while the only turn is taken Heads = %q, want %q", heads, secondByLength)
	}
	leave()
	close(hold)
	if heads := <-done; !reflect.DeepEqual(heads, []string{firstWhole}) {
		t.Errorf("the call whose reader left gives %q, want its answer %q", heads, firstWhole)
	}
	if heads := late.Heads(t.Context(), []mentions.Cut{second}, text.Origins{}); !reflect.DeepEqual(heads, []string{secondByLength}) {
		t.Errorf("the same answer asks again once the turn is free: %q, want %q", heads, secondByLength)
	}
	if heads := display.ForAnswer().Heads(t.Context(), []mentions.Cut{second}, text.Origins{}); !reflect.DeepEqual(heads, []string{secondWhole}) {
		t.Errorf("the next answer gives %q, want %q", heads, secondWhole)
	}
}

func TestACallThatFailsEndsTheCallsOfItsAnswer(t *testing.T) {
	calls := 0
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(context.Context, []doctext.Piece) ([]doctext.Places, error) {
		calls++
		return nil, doctext.ErrLimit
	}}, displayTestLimits)
	cut, _, byLength := linkAtTheCut(t.Name())
	reads := display.ForAnswer()
	for range 2 {
		if heads := reads.Heads(t.Context(), []mentions.Cut{cut}, text.Origins{}); !reflect.DeepEqual(heads, []string{byLength}) {
			t.Fatalf("Heads = %q, want %q", heads, byLength)
		}
	}
	if calls != 1 {
		t.Errorf("the answer made %d calls after a failure, want none", calls-1)
	}
}

func TestALargeAnswerMakesSeveralCallsAndStopsAtItsLimit(t *testing.T) {
	var calls []int
	limits := displayTestLimits
	limits.Bytes = 150 << 10
	display := doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, PlacesFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		size := 0
		for _, piece := range pieces {
			size += len(piece.Markdown)
		}
		calls = append(calls, size)
		return doctext.Go().Places(ctx, pieces)
	}}, limits)
	cuts := make([]mentions.Cut, 400)
	for index := range cuts {
		cuts[index], _, _ = linkAtTheCut(t.Name() + strings.Repeat("y", index%50) + strings.Repeat("z", index/50))
		cuts[index].Text += " " + strings.Repeat("word ", 180)
	}
	display.ForAnswer().Heads(t.Context(), cuts, text.Origins{})
	total := 0
	for _, size := range calls {
		if size > 64<<10 {
			t.Errorf("one call holds %d bytes of Markdown, want at most 64 KB", size)
		}
		total += size
	}
	if len(calls) < 3 || total > limits.Bytes {
		t.Errorf("the calls hold %v bytes, want at least three calls and at most %d bytes", calls, limits.Bytes)
	}
}

func TestErrorsOfATurnSayThatThereIsNoAnswer(t *testing.T) {
	if !errors.Is(doctext.ErrUnavailable, doctext.ErrNoAnswer) {
		t.Fatal("ErrUnavailable is no ErrNoAnswer")
	}
}
''')
