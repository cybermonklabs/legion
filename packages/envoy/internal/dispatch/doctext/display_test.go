package doctext_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/poolguard"
)

var displayLimits = doctext.DisplayLimits{Calls: 2, Wait: 150 * time.Millisecond, Text: 256 << 10, Bytes: 512 << 10}

func withTurns(calls int) doctext.DisplayLimits {
	limits := displayLimits
	limits.Calls = calls
	return limits
}

func textsOf(t *testing.T, markdowns ...string) []doctext.DisplayText {
	t.Helper()
	texts := make([]doctext.DisplayText, len(markdowns))
	for index, markdown := range markdowns {
		texts[index] = doctext.DisplayText{Markdown: t.Name() + " " + markdown, Mode: pmdoc.DisplayLatest}
	}
	return texts
}

func wantTrees(t *testing.T, got []json.RawMessage, texts []doctext.DisplayText, shown ...bool) {
	t.Helper()
	if len(got) != len(texts) {
		t.Fatalf("%d trees for %d texts", len(got), len(texts))
	}
	for index, text := range texts {
		var want json.RawMessage
		if shown[index] {
			want = pmdoc.DisplayJSONUnder(pmdoc.ServedSchema(), pmdoc.TextSum(text.Markdown), text.Markdown, text.Mode)
		}
		if string(got[index]) != string(want) {
			t.Errorf("text %d: the tree is %.200s, want %.200s", index, got[index], want)
		}
	}
}

type asker struct {
	name  string
	reads func(*doctext.Display) *doctext.DisplayReads
}

var (
	reader     = asker{"a reader", (*doctext.Display).ForAnswer}
	snapshot   = asker{"a reader in a snapshot", (*doctext.Display).InSnapshot}
	background = asker{"the background", (*doctext.Display).Later}
	write      = asker{"a write", (*doctext.Display).InWrite}
)

type asks struct {
	name string
	ask  func(ctx context.Context, reads *doctext.DisplayReads, text string) error
}

var (
	asksTrees = asks{"Trees", func(ctx context.Context, reads *doctext.DisplayReads, text string) error {
		_, err := reads.Trees(ctx, []doctext.DisplayText{{Markdown: text}})
		return err
	}}
	asksRead = asks{"Read", func(ctx context.Context, reads *doctext.DisplayReads, text string) error {
		_, err := reads.Read(ctx, []doctext.Piece{{Markdown: text, Source: doctext.Stored, Place: doctext.Whole}})
		return err
	}}
	asksWrite = asks{"Write", func(ctx context.Context, reads *doctext.DisplayReads, text string) error {
		_, err := reads.Write(ctx, []doctext.Run{{Blocks: []*pmdoc.Node{{Type: "paragraph"}}, Place: doctext.Whole}})
		return err
	}}
)

// gatedDisplay is a Display whose every call, also one of Read and of Write, stands at the gate.
func gatedDisplay(limits doctext.DisplayLimits) (*doctext.Display, *doctexttest.Gate) {
	shown, gate := doctexttest.GatedDisplay()
	return doctext.NewDisplay(doctexttest.Codec{
		WriterNumber: doctext.EditorWriter,
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			gate.Hold()
			return doctext.Go().Read(ctx, pieces)
		},
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			gate.Hold()
			return doctext.Go().Write(ctx, runs)
		},
	}, shown, limits), gate
}

func TestWhoWaitsForATurn(t *testing.T) {
	t.Parallel()
	const never = time.Duration(-1)
	waits := displayLimits.Wait
	rows := []struct {
		who     asker
		asks    asks
		holders []asker
		comes   time.Duration
		begins  time.Duration
		ends    time.Duration
		err     error
	}{
		{who: reader, asks: asksTrees, holders: []asker{reader}, comes: never},
		{who: reader, asks: asksTrees, holders: []asker{background}, comes: never},
		{who: reader, asks: asksTrees, holders: []asker{reader, reader}, comes: never, begins: never, ends: waits, err: doctext.ErrUnavailable},
		{who: reader, asks: asksTrees, holders: []asker{reader, background}, comes: waits - time.Millisecond, begins: waits - time.Millisecond},
		{who: reader, asks: asksTrees, holders: []asker{reader, reader}, comes: waits + time.Millisecond, begins: never, ends: waits, err: doctext.ErrUnavailable},
		{who: snapshot, asks: asksTrees, holders: []asker{reader}, comes: never},
		{who: snapshot, asks: asksTrees, holders: []asker{reader, snapshot}, comes: never, begins: never, ends: waits, err: doctext.ErrUnavailable},
		{who: background, asks: asksTrees, holders: nil, comes: never},
		{who: background, asks: asksTrees, holders: []asker{reader}, comes: never},
		{who: background, asks: asksTrees, holders: []asker{background}, comes: 3 * time.Hour, begins: 3 * time.Hour},
		{who: background, asks: asksTrees, holders: []asker{reader, reader}, comes: 3 * time.Hour, begins: 3 * time.Hour},
		{who: background, asks: asksTrees, holders: []asker{reader, reader}, comes: never, begins: never, ends: 24 * time.Hour, err: context.DeadlineExceeded},
		{who: write, asks: asksTrees, holders: nil, comes: never},
		{who: write, asks: asksTrees, holders: []asker{reader, reader}, comes: never},
		{who: write, asks: asksWrite, holders: []asker{reader, background}, comes: never},
		{who: reader, asks: asksRead, holders: []asker{reader, reader}, comes: never, begins: never, ends: waits, err: doctext.ErrUnavailable},
		{who: reader, asks: asksWrite, holders: []asker{reader, reader}, comes: never, begins: never, ends: waits, err: doctext.ErrUnavailable},
	}
	for index, row := range rows {
		holders := make([]string, len(row.holders))
		for at, holder := range row.holders {
			holders[at] = holder.name
		}
		t.Run(fmt.Sprintf("%d %s asks for %s while %d calls run (%s)", index, row.who.name, row.asks.name, len(holders), strings.Join(holders, ", ")), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				display, gate := gatedDisplay(displayLimits)
				for at, holder := range row.holders {
					go func() {
						_ = asksTrees.ask(t.Context(), holder.reads(display), fmt.Sprintf("%s, holder %d", t.Name(), at))
					}()
					synctest.Wait()
				}
				if gate.Running() != len(row.holders) {
					t.Fatalf("%d calls run, want %d", gate.Running(), len(row.holders))
				}
				asked := time.Now()
				var ended time.Duration
				var err error
				done := make(chan struct{})
				go func() {
					defer close(done)
					ctx, cancel := context.WithTimeout(t.Context(), 24*time.Hour)
					defer cancel()
					err = row.asks.ask(ctx, row.who.reads(display), t.Name()+" asked")
					ended = time.Since(asked)
				}()
				synctest.Wait()
				running := len(row.holders)
				if row.comes > 0 {
					time.Sleep(row.comes - 1)
					synctest.Wait()
					if gate.Running() > running {
						t.Errorf("the call ran before a turn came, want it to begin after %v", row.begins)
					}
					time.Sleep(1)
					gate.LetOneGo()
					synctest.Wait()
					running--
				}
				if began := gate.Running() > running; began != (row.begins != never) {
					t.Errorf("the call began: %t, want %t", began, row.begins != never)
				}
				if row.begins == never {
					<-done
					if ended != row.ends {
						t.Errorf("the answer came after %v, want %v", ended, row.ends)
					}
				}
				gate.Open()
				<-done
				if !errors.Is(err, row.err) {
					t.Errorf("the answer ends in %v, want %v", err, row.err)
				}
			})
		})
	}
}

func TestOneAnswerWaitsOnceForAllItsCalls(t *testing.T) {
	t.Parallel()
	occupy := func(t *testing.T, display *doctext.Display) {
		t.Helper()
		for index := range displayLimits.Calls {
			go func() {
				_ = asksTrees.ask(t.Context(), display.ForAnswer(), fmt.Sprintf("%s, holder %d", t.Name(), index))
			}()
		}
		synctest.Wait()
	}
	long := func(t *testing.T) []doctext.DisplayText {
		t.Helper()
		return textsOf(t, strings.Repeat("one ", 15<<10), strings.Repeat("two ", 15<<10))
	}
	t.Run("no turn comes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			display, gate := gatedDisplay(displayLimits)
			occupy(t, display)
			asked, reads, texts := time.Now(), display.ForAnswer(), long(t)
			trees, err := reads.Trees(t.Context(), texts)
			if took := time.Since(asked); !errors.Is(err, doctext.ErrUnavailable) || took != displayLimits.Wait {
				t.Fatalf("the answer came after %v with %v, want ErrUnavailable after %v", took, err, displayLimits.Wait)
			}
			wantTrees(t, trees, texts, false, false)
			gate.Open()
			synctest.Wait()
			for _, asks := range []asks{asksTrees, asksRead, asksWrite} {
				if err := asks.ask(t.Context(), reads, t.Name()+" later"); !errors.Is(err, doctext.ErrUnavailable) {
					t.Errorf("%s after the turn that did not come ends in %v, want ErrUnavailable", asks.name, err)
				}
			}
			if err := asksTrees.ask(t.Context(), display.ForAnswer(), t.Name()+" later"); err != nil {
				t.Errorf("another answer ends in %v", err)
			}
		})
	})
	t.Run("the second turn does not come", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			display, gate := gatedDisplay(displayLimits)
			occupy(t, display)
			defer gate.Open()
			asked, texts, done := time.Now(), long(t), make(chan struct{})
			go func() {
				defer close(done)
				trees, err := display.ForAnswer().Trees(t.Context(), texts)
				if took := time.Since(asked); !errors.Is(err, doctext.ErrUnavailable) || took != displayLimits.Wait {
					t.Errorf("the answer came after %v with %v, want ErrUnavailable after %v for both its turns", took, err, displayLimits.Wait)
				}
				wantTrees(t, trees, texts, true, false)
			}()
			synctest.Wait()
			go func() { _ = asksTrees.ask(t.Context(), display.Later(), t.Name()+" behind") }()
			time.Sleep(100 * time.Millisecond)
			gate.LetOneGo()
			synctest.Wait()
			gate.LetOneGo()
			synctest.Wait()
			go func() { _ = asksTrees.ask(t.Context(), display.InWrite(), t.Name()+" a write") }()
			synctest.Wait()
			if gate.Running() != displayLimits.Calls+1 {
				t.Errorf("%d calls run, want the two turns and the write", gate.Running())
			}
			<-done
		})
	})
}

func TestATurnComesBack(t *testing.T) {
	t.Parallel()
	failing := func(err error) func(*testing.T, *doctexttest.Gate) ([]json.RawMessage, error) {
		return func(*testing.T, *doctexttest.Gate) ([]json.RawMessage, error) { return nil, err }
	}
	outcomes := []struct {
		name  string
		leave bool
		tree  func(t *testing.T, gate *doctexttest.Gate) ([]json.RawMessage, error)
	}{
		{name: "after an answer", tree: func(*testing.T, *doctexttest.Gate) ([]json.RawMessage, error) {
			return make([]json.RawMessage, 1), nil
		}},
		{name: "after an error", tree: failing(doctext.ErrLimit)},
		{name: "after a codec that panics", tree: func(*testing.T, *doctexttest.Gate) ([]json.RawMessage, error) { panic("the codec") }},
		{name: "after a reader that left", leave: true, tree: func(_ *testing.T, gate *doctexttest.Gate) ([]json.RawMessage, error) {
			gate.Hold()
			return make([]json.RawMessage, 1), nil
		}},
	}
	for _, outcome := range outcomes {
		for _, who := range []asker{reader, background} {
			t.Run(outcome.name+", "+who.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					gate, first := doctexttest.NewGate(), true
					display := doctext.NewDisplay(doctext.Go(), doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
						if first {
							first = false
							return outcome.tree(t, gate)
						}
						return doctext.GoDisplay().Trees(ctx, texts)
					}}, withTurns(1))
					ctx, leave := context.WithCancel(t.Context())
					defer leave()
					done := make(chan struct{})
					go func() {
						defer close(done)
						defer func() { _ = recover() }()
						_ = asksTrees.ask(ctx, who.reads(display), t.Name()+" first")
					}()
					synctest.Wait()
					if outcome.leave {
						waiting := make(chan error)
						go func() { waiting <- asksTrees.ask(ctx, display.Later(), t.Name()+" waits") }()
						synctest.Wait()
						leave()
						if err := <-waiting; !errors.Is(err, context.Canceled) {
							t.Errorf("who waited and left ends in %v, want its own context's error", err)
						}
						gate.Open()
					}
					<-done
					for _, next := range []asker{reader, background} {
						asked := time.Now()
						err := asksTrees.ask(t.Context(), next.reads(display), t.Name()+" then "+next.name)
						if took := time.Since(asked); err != nil || took != 0 {
							t.Errorf("then %s has its answer after %v with %v, want the turn at once", next.name, took, err)
						}
					}
				})
			})
		}
	}
}

func TestTwoReadersOfOneTextShareOneCall(t *testing.T) {
	t.Parallel()
	type answer struct {
		trees []json.RawMessage
		err   error
		took  time.Duration
	}
	ask := func(ctx context.Context, display *doctext.Display, texts []doctext.DisplayText) chan answer {
		came, asked := make(chan answer, 1), time.Now()
		go func() {
			trees, err := display.ForAnswer().Trees(ctx, texts)
			came <- answer{trees, err, time.Since(asked)}
		}()
		synctest.Wait()
		return came
	}
	rows := []struct {
		name   string
		leaves bool
		takes  time.Duration
		second error
		waits  time.Duration
	}{
		{name: "both stay", takes: 100 * time.Millisecond, waits: 100 * time.Millisecond},
		{name: "the first leaves", leaves: true, takes: 100 * time.Millisecond, waits: 100 * time.Millisecond},
		{name: "the call takes longer than the second waits", takes: time.Second, second: doctext.ErrUnavailable, waits: displayLimits.Wait},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				display, gate := gatedDisplay(withTurns(1))
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				texts := textsOf(t, "shared")
				first, second := ask(ctx, display, texts), ask(t.Context(), display, texts)
				if gate.Running() != 1 {
					t.Errorf("%d calls run for one text, want 1", gate.Running())
				}
				if row.leaves {
					leave()
				}
				time.Sleep(row.takes)
				gate.LetOneGo()
				synctest.Wait()
				if gate.Running() != 0 {
					t.Error("the text is read a second time")
				}
				if came := <-first; came.err != nil {
					t.Errorf("the first answer ends in %v", came.err)
				} else {
					wantTrees(t, came.trees, texts, true)
				}
				came := <-second
				if !errors.Is(came.err, row.second) || came.took != row.waits {
					t.Errorf("the second answer came after %v with %v, want %v with %v", came.took, came.err, row.waits, row.second)
				}
				wantTrees(t, came.trees, texts, row.second == nil)
			})
		})
	}
	t.Run("both waited for a turn", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			display, gate := gatedDisplay(withTurns(1))
			other := ask(t.Context(), display, textsOf(t, "another"))
			texts := textsOf(t, "shared")
			first, second := ask(t.Context(), display, texts), ask(t.Context(), display, texts)
			for range 2 {
				gate.LetOneGo()
				synctest.Wait()
			}
			if gate.Running() != 0 {
				t.Error("who had its turn second reads the text again")
			}
			for _, answered := range []chan answer{other, first, second} {
				if came := <-answered; came.err != nil {
					t.Error(came.err)
				}
			}
		})
	})
	t.Run("a write shares no call", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			display, gate := gatedDisplay(withTurns(1))
			texts := textsOf(t, "shared")
			first := ask(t.Context(), display, texts)
			go func() { _, _ = display.InWrite().Trees(t.Context(), texts) }()
			synctest.Wait()
			if gate.Running() != 2 {
				t.Errorf("%d calls run, want the reader's and the write's", gate.Running())
			}
			gate.Open()
			<-first
		})
	})
}

func TestALeavingReaderEndsNoCall(t *testing.T) {
	t.Parallel()
	for _, asks := range []asks{asksTrees, asksRead, asksWrite} {
		for _, who := range []asker{reader, snapshot, background, write} {
			t.Run(asks.name+", "+who.name, func(t *testing.T) {
				t.Parallel()
				ctx, leave := context.WithCancel(t.Context())
				check := func(running context.Context) {
					leave()
					if running.Err() != nil {
						t.Errorf("the call ends with its reader: %v", running.Err())
					}
				}
				display := doctext.NewDisplay(doctexttest.Codec{
					ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
						check(ctx)
						return make([]doctext.Reading, len(pieces)), nil
					},
					WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
						check(ctx)
						return make([]doctext.Writing, len(runs)), nil
					},
				}, doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
					check(ctx)
					return make([]json.RawMessage, len(texts)), nil
				}}, displayLimits)
				if err := asks.ask(ctx, who.reads(display), t.Name()); err != nil {
					t.Error(err)
				}
				if ctx.Err() == nil {
					t.Error("no call was made")
				}
			})
		}
	}
}

// sizedDisplay notes the bytes of each text of each call, and answers every text.
func sizedDisplay() (display *doctext.Display, calls *[][]int) {
	calls = &[][]int{}
	return doctext.NewDisplay(doctexttest.Codec{WriterNumber: doctext.EditorWriter, ReadFunc: func(_ context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		var sizes []int
		for _, piece := range pieces {
			sizes = append(sizes, len(piece.Markdown)>>10)
		}
		*calls = append(*calls, sizes)
		return make([]doctext.Reading, len(pieces)), nil
	}}, doctexttest.Display{TreesFunc: func(_ context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
		var sizes []int
		trees := make([]json.RawMessage, len(texts))
		for index, text := range texts {
			sizes = append(sizes, len(text.Markdown)>>10)
			trees[index] = json.RawMessage(fmt.Sprint(len(text.Markdown) >> 10))
		}
		*calls = append(*calls, sizes)
		return trees, nil
	}}, displayLimits), calls
}

func TestACallHoldsAtMost64KiBOfMarkdown(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		who   asker
		sizes []int
		calls [][]int
		left  []int
	}{
		{name: "a large text between small ones", who: reader, sizes: []int{30, 31, 32, 100, 1, 2}, calls: [][]int{{30, 31}, {32}, {100}, {1, 2}}},
		{name: "a text past the longest that an answer reads", who: reader, sizes: []int{3, 300, 4}, calls: [][]int{{3, 4}}, left: []int{300}},
		{name: "an answer past its Markdown", who: snapshot, sizes: []int{200, 210, 110, 40}, calls: [][]int{{200}, {210}, {40}}, left: []int{110}},
		{name: "the background reads them all", who: background, sizes: []int{200, 210, 110, 300}, calls: [][]int{{200}, {210}, {110}, {300}}},
		{name: "a write reads them all", who: write, sizes: []int{200, 210, 110, 300, 1}, calls: [][]int{{200}, {210}, {110}, {300}, {1}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			texts := make([]doctext.DisplayText, len(row.sizes))
			pieces := make([]doctext.Piece, len(row.sizes))
			for index, size := range row.sizes {
				name := fmt.Sprintf("%s %d ", t.Name(), size)
				texts[index].Markdown = name + strings.Repeat("a", size<<10-len(name))
				pieces[index].Markdown = texts[index].Markdown
			}
			display, calls := sizedDisplay()
			trees, err := row.who.reads(display).Trees(t.Context(), texts)
			if !slices.EqualFunc(*calls, row.calls, slices.Equal[[]int]) {
				t.Errorf("the calls for trees hold %v KiB, want %v", *calls, row.calls)
			}
			if errors.Is(err, doctext.ErrUnavailable) != (row.left != nil) {
				t.Errorf("the trees come with %v, and %v KiB stay out", err, row.left)
			}
			for index, size := range row.sizes {
				want := fmt.Sprint(size)
				if slices.Contains(row.left, size) {
					want = ""
				}
				if string(trees[index]) != want {
					t.Errorf("the text of %d KiB has the tree %q, want %q", size, trees[index], want)
				}
			}
			display, calls = sizedDisplay()
			readings, err := row.who.reads(display).Read(t.Context(), pieces)
			if row.left != nil {
				if !errors.Is(err, doctext.ErrUnavailable) || readings != nil || len(*calls) != 0 {
					t.Errorf("the readings are %v with %v after %v, want none at all", readings, err, *calls)
				}
				return
			}
			if err != nil || len(readings) != len(pieces) || !slices.EqualFunc(*calls, row.calls, slices.Equal[[]int]) {
				t.Errorf("%d readings with %v, and the calls hold %v KiB, want %v", len(readings), err, *calls, row.calls)
			}
		})
	}
}

func TestWhatCameStandsBesideTheError(t *testing.T) {
	t.Parallel()
	for _, who := range []asker{reader, snapshot, write} {
		t.Run(who.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			display := doctext.NewDisplay(doctext.Go(), doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
				if calls++; calls > 1 {
					return nil, doctext.ErrLimit
				}
				return doctext.GoDisplay().Trees(ctx, texts)
			}}, displayLimits)
			texts := textsOf(t, strings.Repeat("one ", 15<<10), strings.Repeat("two ", 15<<10), strings.Repeat("three ", 10<<10))
			trees, err := who.reads(display).Trees(t.Context(), texts)
			if !errors.Is(err, doctext.ErrLimit) || calls != 2 {
				t.Errorf("%d calls and %v, want two and ErrLimit", calls, err)
			}
			wantTrees(t, trees, texts, true, false, false)
		})
	}
}

func TestEachTextIsAskedForOnce(t *testing.T) {
	t.Parallel()
	var asked []doctext.DisplayText
	display := doctext.NewDisplay(doctext.Go(), doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
		asked = append(asked, texts...)
		return doctext.GoDisplay().Trees(ctx, texts)
	}}, displayLimits)
	texts := textsOf(t, "one", "two <!-- note -->", "one", "two <!-- note -->")
	texts[3].Mode = pmdoc.DisplayBody
	texts = append(texts, doctext.DisplayText{})
	trees, err := display.ForAnswer().Trees(t.Context(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if want := []doctext.DisplayText{texts[0], texts[1], texts[3]}; !slices.Equal(asked, want) {
		t.Errorf("the call holds %v, want %v", asked, want)
	}
	wantTrees(t, trees, texts, true, true, true, true, false)
}

func TestTheBackgroundAsksAloneForATextPastTheLimit(t *testing.T) {
	t.Parallel()
	for _, who := range []asker{background, reader} {
		t.Run(who.name, func(t *testing.T) {
			t.Parallel()
			var calls []int
			display := doctext.NewDisplay(doctext.Go(), doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
				calls = append(calls, len(texts))
				if slices.ContainsFunc(texts, func(text doctext.DisplayText) bool { return strings.Contains(text.Markdown, "endless") }) {
					return nil, doctext.ErrLimit
				}
				return doctext.GoDisplay().Trees(ctx, texts)
			}}, displayLimits)
			texts := textsOf(t, "one", "endless", "three")
			trees, err := who.reads(display).Trees(t.Context(), texts)
			if who.name == reader.name {
				if !errors.Is(err, doctext.ErrLimit) || !slices.Equal(calls, []int{3}) {
					t.Errorf("the calls hold %v texts and end in %v, want one call and ErrLimit", calls, err)
				}
				wantTrees(t, trees, texts, false, false, false)
				return
			}
			if err != nil || !slices.Equal(calls, []int{3, 1, 1, 1}) {
				t.Errorf("the calls hold %v texts and end in %v, want each text alone after the first call", calls, err)
			}
			wantTrees(t, trees, texts, true, false, true)
		})
	}
}

func TestTheBackgroundAsksAgainWhereNoAnswerComes(t *testing.T) {
	t.Parallel()
	refusing := func(answers int) (*doctext.Display, *int) {
		calls := 0
		return doctext.NewDisplay(doctext.Go(), doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
			if calls++; calls < answers {
				return nil, doctext.ErrUnavailable
			}
			return doctext.GoDisplay().Trees(ctx, texts)
		}}, displayLimits), &calls
	}
	t.Run("until one comes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			display, calls := refusing(9)
			asked, texts := time.Now(), textsOf(t, "one")
			trees, err := display.Later().Trees(t.Context(), texts)
			if took := time.Since(asked); err != nil || took != (1+2+4+8+16+32+60+60)*time.Second {
				t.Errorf("the answer came after %v and %d calls with %v", took, *calls, err)
			}
			wantTrees(t, trees, texts, true)
		})
	})
	t.Run("until its context ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			display, calls := refusing(100)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := display.Later().Trees(ctx, textsOf(t, "one")); !errors.Is(err, doctext.ErrUnavailable) || *calls != 4 {
				t.Errorf("after %d calls the answer ends in %v, want four and ErrUnavailable", *calls, err)
			}
		})
	})
	t.Run("a reader asks once", func(t *testing.T) {
		t.Parallel()
		display, calls := refusing(2)
		if _, err := display.ForAnswer().Trees(t.Context(), textsOf(t, "one")); !errors.Is(err, doctext.ErrUnavailable) || *calls != 1 {
			t.Errorf("after %d calls the answer ends in %v, want one and ErrUnavailable", *calls, err)
		}
	})
}

func TestAnAnswerThatHoldsAConnectionGetsNoTurn(t *testing.T) {
	t.Parallel()
	calls := 0
	display := doctext.NewDisplay(doctext.Go(), doctexttest.Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
		calls++
		return doctext.GoDisplay().Trees(ctx, texts)
	}}, displayLimits)
	holding, release := poolguard.HoldsConnection(t.Context())
	reads := display.ForAnswer()
	for _, asks := range []asks{asksTrees, asksRead, asksWrite} {
		if err := asks.ask(holding, reads, t.Name()); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("%s ends in %v, want ErrUnavailable", asks.name, err)
		}
		if err := asks.ask(holding, (*doctext.Display)(nil).ForAnswer(), t.Name()); !errors.Is(err, doctext.ErrUnavailable) {
			t.Errorf("%s of the Go code ends in %v, want ErrUnavailable", asks.name, err)
		}
	}
	if calls != 0 {
		t.Errorf("%d calls run while the answer holds a connection", calls)
	}
	for _, who := range []asker{snapshot, background, write} {
		for _, asks := range []asks{asksTrees, asksRead, asksWrite} {
			if err := asks.ask(holding, who.reads(display), t.Name()+who.name); err != nil {
				t.Errorf("%s of %s ends in %v", asks.name, who.name, err)
			}
		}
	}
	release()
	if err := asksTrees.ask(holding, reads, t.Name()); err != nil {
		t.Errorf("the same answer ends in %v once it holds no connection", err)
	}
}

func TestTheGoCopyHasNoLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := doctexttest.NewGate()
		display := doctext.NewDisplay(doctext.Go(), doctexttest.Display{WriterNumber: doctext.Go().Writer(), TreesFunc: func(_ context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
			gate.Hold()
			if len(texts) != 3 {
				t.Errorf("the call holds %d texts, want all three", len(texts))
			}
			return make([]json.RawMessage, len(texts)), nil
		}}, doctext.DisplayLimits{Calls: 1, Wait: 1, Text: 1, Bytes: 1})
		for index, who := range []asker{reader, reader, snapshot, background, background, write} {
			go func() {
				text := fmt.Sprintf("%s %d ", t.Name(), index)
				if _, err := who.reads(display).Trees(t.Context(), textsOf(t, text+"a", text+strings.Repeat("b", 100<<10), text+"c")); err != nil {
					t.Errorf("%s: %v", who.name, err)
				}
			}()
		}
		synctest.Wait()
		if gate.Running() != 6 {
			t.Errorf("%d calls run at one time, want all six", gate.Running())
		}
		time.Sleep(time.Hour)
		gate.Open()
		synctest.Wait()
		if err := asksRead.ask(t.Context(), display.ForAnswer(), strings.Repeat("A word. ", 10<<10)); err != nil {
			t.Errorf("Read: %v", err)
		}
	})
}
