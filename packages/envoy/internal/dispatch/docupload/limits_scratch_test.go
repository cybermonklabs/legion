//go:build limits && editorengine

package docupload_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var vocabulary = strings.Fields(`amber river stones carry quiet lanterns through the early market while a patient gardener
	counts seven copper bells and writes their names beside the gate so that every traveller who arrives after the rain
	can find a dry bench a warm cup and an honest answer about the long road north where orchards lean over low walls
	and children trade paper boats for ripe pears before the evening ferry returns with letters maps and folded sails`)

type words struct{ *rand.Rand }

func (w words) some(count int) string {
	out := make([]string, count)
	for index := range out {
		out[index] = vocabulary[w.IntN(len(vocabulary))]
	}
	return strings.Join(out, " ")
}

func (w words) paragraph(size int) string {
	var out strings.Builder
	fmt.Fprintf(&out, "The mark%05d %s", w.IntN(100000), w.some(1))
	next := w.IntN(300)
	for since := 0; out.Len() < size; since++ {
		out.WriteByte(' ')
		switch {
		case since%40 == 39:
			fmt.Fprintf(&out, "mark%05d %s", w.IntN(100000), w.some(1))
		case out.Len() >= next:
			next = out.Len() + w.IntN(310)
			switch w.IntN(6) {
			case 0, 1, 2:
				out.WriteString("`" + w.some(1) + "_" + w.some(1) + "`")
			case 3:
				fmt.Fprintf(&out, "[%s](dispatch://ITEM-%d)", w.some(3), w.IntN(9000))
			default:
				out.WriteString("**" + w.some(5) + "**")
			}
		default:
			out.WriteString(w.some(1))
		}
	}
	return out.String() + "."
}

func (w words) around(block string, size int) string {
	var blocks []string
	for length := len(block); length < size-1200; {
		next := w.paragraph(200 + 200*(len(blocks)%5))
		if len(blocks)%8 == 0 {
			next = "## " + w.some(4)
		}
		blocks = append(blocks, next)
		length += len(next) + 2
	}
	return strings.Join(slices.Insert(blocks, len(blocks)/2, block), "\n\n") + "\n"
}

type sized struct {
	name, markdown string
	least          int
	asSent         bool
	change         func(w words, text string) string
	turns          int
	marked         bool
}

// withMarks puts a comment, a suggestion, an author's mark or a question's on about half of the words of
// the blocks, in spans of a few words, so that most changes stand on such a mark or beside one.
func (w words) withMarks(blocks []*pmdoc.Node) {
	marks := 0
	record := func(kind string) pmdoc.Mark {
		marks++
		id := pmdoc.RecordMarkAttrs{ID: pmdoc.Some(fmt.Sprintf("m%d", marks)), By: pmdoc.Some("user:one")}
		if kind == "proofSuggestion" {
			return pmdoc.Mark{Type: kind, Attrs: pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: id.ID, By: id.By, Kind: pmdoc.Some("replace"), Content: pmdoc.Some("other words")}}}
		}
		return pmdoc.Mark{Type: kind, Attrs: pmdoc.MarkAttrs{Core: id}}
	}
	kinds := []string{"proofComment", "proofSuggestion", "proofAuthored", "dispatchAsk"}
	for _, block := range blocks {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			if !slices.ContainsFunc(node.Children, func(child *pmdoc.Node) bool { return child.Type == "text" }) || node.Type == "code_block" {
				return true
			}
			var children []*pmdoc.Node
			for _, child := range node.Children {
				if child.Type != "text" {
					children = append(children, child)
					continue
				}
				for rest := child.Text; rest != ""; {
					end := min(len(rest), 20+w.IntN(100))
					if blank := strings.IndexByte(rest[end:], ' '); blank >= 0 {
						end += blank
					} else {
						end = len(rest)
					}
					part := *child
					part.Text, rest = rest[:end], rest[end:]
					if w.IntN(2) == 0 {
						part.Marks = append(slices.Clone(child.Marks), record(kinds[w.IntN(len(kinds))]))
					}
					children = append(children, &part)
				}
			}
			node.Children = children
			return false
		})
	}
}

// withOtherItem adds an item to a list, or takes one away.
func withOtherItem(w words, text string) string {
	list := strings.TrimRight(text, "\n")
	items := strings.Split(list, "\n")
	if at := w.IntN(len(items)); w.IntN(3) == 0 {
		items = slices.Delete(items, at, at+1)
	} else {
		items = slices.Insert(items, at, "- "+w.paragraph(60+w.IntN(160)))
	}
	return strings.Join(items, "\n") + text[len(list):]
}

// withOtherNumber adds an item between two others of a numbered list, so that the whole list is read.
func withOtherNumber(w words, text string) string {
	items := strings.Split(text, "\n")
	return strings.Join(slices.Insert(items, 1+w.IntN(len(items)-2), "1. "+w.paragraph(60+w.IntN(160))), "\n")
}

func places(count int) func(w words, text string) string {
	return func(w words, text string) string {
		for range count {
			text = w.changed(text)
		}
		return text
	}
}

func (w words) withSigns(size int) string {
	var out strings.Builder
	out.WriteString("Signs")
	for out.Len() < size {
		switch w.IntN(12) {
		case 0:
			fmt.Fprintf(&out, " %s_%s", w.some(1), w.some(1))
		case 1:
			fmt.Fprintf(&out, " [%s]", w.some(1))
		case 2:
			fmt.Fprintf(&out, " https://example.test/%s_%d", w.some(1), w.IntN(100))
		default:
			out.WriteString(" " + w.some(6))
		}
	}
	return out.String() + "."
}

func (w words) documents() []sized {
	const mib = 1<<20 - 4096
	var out []sized
	for _, size := range []int{7 << 10, 68 << 10, 308 << 10, mib} {
		out = append(out, sized{name: fmt.Sprintf("%d KB", size>>10), markdown: w.around(w.paragraph(1000), size), least: 100})
	}
	out = append(out, sized{name: "308 KB, a paragraph of 3.9 KB", markdown: w.around(w.paragraph(3900), 308<<10), least: 3800}, sized{name: "308 KB, a paragraph of 15 KB", markdown: w.around(w.paragraph(15<<10), 308<<10), least: 14 << 10})
	for _, size := range []int{68 << 10, 308 << 10} {
		out = append(out, sized{name: fmt.Sprintf("%d KB with front matter", size>>10), markdown: "---\ntitle: " + w.some(4) + "\nabout: " + w.some(20) + "\nstate: draft\n---\n\n" + w.around(w.paragraph(1000), size), least: 100})
	}
	for _, count := range []int{30, 100} {
		items := make([]string, count)
		for index := range items {
			items[index] = "- " + w.paragraph(60+w.IntN(160))
		}
		list := strings.Join(items, "\n")
		out = append(out, sized{name: fmt.Sprintf("68 KB, an item more or less of %d", count), markdown: w.around(list, 68<<10), least: 60 * count, change: withOtherItem})
		out = append(out, sized{name: fmt.Sprintf("68 KB, words in a list of %d", count), markdown: w.around(list, 68<<10), least: 60 * count})
		for index := range items {
			items[index] = fmt.Sprintf("%d. %s", index+1, strings.TrimPrefix(items[index], "- "))
		}
		out = append(out, sized{name: fmt.Sprintf("68 KB, a number more of %d", count), markdown: w.around(strings.Join(items, "\n"), 68<<10), least: 60 * count, change: withOtherNumber})
	}
	items := make([]string, 2500)
	for index := range items {
		items[index] = "- " + w.paragraph(60+w.IntN(160))
	}
	for _, block := range []struct{ name, text string }{
		{"a list of 100", strings.Join(items[:100], "\n")}, {"a list of 2,500", strings.Join(items, "\n")}, {"a paragraph of 15 KB", w.paragraph(15 << 10)}, {"a paragraph of 300 KB", w.paragraph(300 << 10)},
	} {
		for _, count := range []int{10, 30} {
			out = append(out, sized{name: fmt.Sprintf("%d places of %s", count, block.name), markdown: w.around(block.text, max(68<<10, len(block.text)+8<<10)), least: len(block.text) / 2, change: places(count)})
		}
	}
	for _, size := range []int{4, 16, 32} {
		out = append(out, sized{name: fmt.Sprintf("68 KB, %d KB in the agent's spelling", size), markdown: w.around(w.withSigns(size<<10), 68<<10), least: 100, asSent: true})
	}
	var sections []string
	for length := 0; length < 68<<10; {
		items := make([]string, 6)
		for index := range items {
			items[index] = "* " + w.paragraph(60+w.IntN(120))
		}
		section := "## " + w.some(4) + "\n\n" + w.paragraph(500) + "\n\n" + strings.Join(items, "\n") + "\n\n" + w.paragraph(300)
		sections = append(sections, section)
		length += len(section)
	}
	out = append(out, sized{name: "68 KB, each list with other signs", markdown: strings.Join(sections, "\n\n") + "\n", least: 200, asSent: true})
	out = append(out, sized{name: "1 MB, one paragraph of 640 KB", least: 600_000, markdown: w.around(w.paragraph(640_000), mib)})
	var long []string
	for size := 50_000; size <= 100_000; size += 10_000 {
		long = append(long, w.paragraph(size), w.paragraph(400))
	}
	out = append(out, sized{name: "1 MB, paragraphs of 50 to 100 KB", markdown: w.around(strings.Join(long, "\n\n"), mib), least: 50_000})
	rows := []string{"| Name | What it says | Where |", "| --- | --- | --- |"}
	for range 1000 {
		rows = append(rows, "| "+w.some(2)+" | "+strings.TrimSuffix(w.paragraph(500), ".")+" | `"+w.some(1)+"` |")
	}
	out = append(out, sized{name: "1 MB, a table of 1,000 rows", markdown: w.around(strings.Join(rows, "\n"), mib), least: 400_000})
	var tasks []string
	for size := 50_000; size <= 150_000; size += 20_000 {
		var inner []string
		for length := 0; length < size; {
			next := w.paragraph(300 + w.IntN(6000))
			inner = append(inner, next)
			length += len(next) + 2
		}
		tasks = append(tasks, fmt.Sprintf(":::plan_task{#t%d}\n%s\n:::", len(tasks)+1, strings.Join(inner, "\n\n")), w.paragraph(400))
	}
	commented := []string{"308 KB", "68 KB, words in a list of 100", "308 KB, a paragraph of 15 KB", "30 places of a paragraph of 15 KB", "1 MB, one paragraph of 640 KB", "1 MB, a table of 1,000 rows"}
	for _, one := range out {
		if slices.Contains(commented, one.name) {
			one.name, one.marked = one.name+", commented", true
			out = append(out, one)
		}
	}
	return append(out, sized{name: "1 MB, typed blocks of 50 to 150 KB", markdown: w.around(strings.Join(tasks, "\n\n"), mib), least: 50_000, turns: 10})
}

var wordsAlone = regexp.MustCompile(` [a-z]+( [a-z]+){2,}`)

func (w words) changed(text string) string {
	start := w.IntN(max(len(text)-400, 1))
	found := wordsAlone.FindStringIndex(text[start:])
	if found == nil {
		start, found = 0, wordsAlone.FindStringIndex(text)
	}
	if found == nil {
		return text + " " + w.some(3)
	}
	from, to := start+found[0]+1, start+found[1]
	old := strings.Split(text[from:to], " ")
	var next string
	switch w.IntN(5) {
	case 0, 1:
		next = w.some(1+w.IntN(3)) + "s"
	case 2:
		next = old[0] + " " + w.some(4) + " `" + w.some(1) + "_x` and **" + w.some(2) + "**, " + w.some(2) + ","
	case 3:
		next = "see [the " + w.some(1) + "](dispatch://ITEM-7)"
	default:
		next = "**" + old[0] + "**"
	}
	return text[:from] + strings.Join(append([]string{next}, old[1:]...), " ") + text[to:]
}

func settled(t *testing.T, markdown string) *pmdoc.RenderedDocument {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return laidOut(t, tree)
}

func measured(walls []time.Duration) string {
	slices.Sort(walls)
	at := func(share float64) float64 {
		return float64(walls[int(share*float64(len(walls)-1))].Microseconds()) / 1000
	}
	return fmt.Sprintf("p50 %8.2f  p95 %8.2f  max %8.2f ms", at(0.5), at(0.95), at(1))
}

type timedCaller struct {
	*editorengine.Engine
	calls, inside atomic.Int64
}

func (c *timedCaller) Call(ctx context.Context, request []byte) (string, error) {
	started := time.Now()
	answer, err := c.Engine.Call(ctx, request)
	c.calls.Add(1)
	c.inside.Add(int64(time.Since(started)))
	return answer, err
}

func TestLimits(t *testing.T) {
	engine, err := editorengine.New(editorengine.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	timed := &timedCaller{Engine: engine}
	editor := editorcode.New(timed, pmdoc.ServedSchema)
	if _, err := editor.Read(t.Context(), []doctext.Piece{{Markdown: "One\n", Place: doctext.Whole}}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(t.Context()); err != nil {
		t.Fatal(err)
	}
	count, _ := strconv.Atoi(os.Getenv("LIMITS_COUNT"))
	count = max(count, 20)
	fmt.Printf("processors %d, uploads of each kind %d\n", runtime.GOMAXPROCS(0), count)
	w := words{rand.New(rand.NewPCG(8402, 1))}
	only := regexp.MustCompile(os.Getenv("LIMITS_ONLY"))
	for _, document := range w.documents() {
		if !only.MatchString(document.name) {
			continue
		}
		change := document.change
		if change == nil {
			change = words.changed
		}
		byGo := settled(t, document.markdown)
		byEditor, ok := respelled(t, editor, document.markdown)
		if !ok {
			t.Fatalf("%s has no text of the editor", document.name)
		}
		byEditor.Layout = byEditor.Layout.WithEditorBytes(wholeBlocksOf(byEditor))
		storedOf := map[string]*pmdoc.RenderedDocument{"go    ": byGo, "editor": byEditor}
		if document.marked {
			for _, stored := range storedOf {
				words{rand.New(rand.NewPCG(8402, 3))}.withMarks(stored.Tree.Children)
			}
		}
		sentOf := map[string][]string{}
		for arm, stored := range storedOf {
			changes := words{rand.New(rand.NewPCG(8402, 2))}
			text, layout := stored.Markdown, stored.Layout.Blocks()
			var large []pmdoc.Bytes
			if document.asSent {
				text = document.markdown
				at := 0
				for block := range strings.SplitSeq(text, "\n\n") {
					if len(block) >= document.least && !strings.HasPrefix(block, "Signs") && !strings.HasPrefix(block, "* ") {
						large = append(large, pmdoc.Bytes{From: at, To: at + len(block)})
					}
					at += len(block) + 2
				}
			} else {
				for index, block := range layout {
					if block.To-block.From >= document.least && stored.Tree.Children[index].Type != "heading" {
						large = append(large, pmdoc.Bytes{From: block.From, To: block.To})
					}
				}
			}
			for range count {
				block := large[changes.IntN(len(large))]
				sentOf[arm] = append(sentOf[arm], text[:block.From]+change(changes, text[block.From:block.To])+text[block.To:])
			}
		}
		sumsOf := map[string][][]byte{}
		if document.asSent {
			for arm, codec := range map[string]doctext.Codec{"go    ": doctext.Go(), "editor": editor} {
				var walls []time.Duration
				for _, text := range sentOf[arm][:10] {
					started := time.Now()
					reading, err := docupload.Read(t.Context(), codec, storedOf[arm], text, func() ([][]byte, error) { return nil, nil })
					if err != nil {
						t.Fatal(err)
					}
					walls = append(walls, time.Since(started))
					sumsOf[arm] = reading.Alike
				}
				fmt.Printf("%-34s %-30s %s  %s  %d parts read alike\n", document.name, "the first upload, reading alone", arm, measured(walls), len(sumsOf[arm]))
			}
		}
		var counting []time.Duration
		for _, text := range sentOf["go    "] {
			started := time.Now()
			docupload.ReachOf(storedOf["go    "], text)
			counting = append(counting, time.Since(started))
		}
		fmt.Printf("%-34s %-30s %s  %s\n", document.name, "the count alone", "go    ", measured(counting))
		results := map[string][]string{}
		for _, load := range []struct {
			name    string
			writers int
			paced   bool
		}{{"1 writer", 1, false}, {"32 writers, one a second each", 32, true}, {"32 writers without a pause", 32, false}} {
			type armed struct {
				name  string
				codec doctext.Codec
			}
			turns := 2
			if load.paced {
				turns = max(turns, document.turns)
			}
			for _, arm := range slices.Repeat([]armed{{"go    ", doctext.Go()}, {"editor", editor}}, turns) {
				runtime.GC()
				timed.calls.Store(0)
				timed.inside.Store(0)
				walls, got, whys := make([]time.Duration, count*min(load.writers, 4)), make([]string, count), map[string]int{}
				var next atomic.Int64
				var mu sync.Mutex
				var running sync.WaitGroup
				begun := time.Now()
				upload := func(at int, started time.Time) {
					text, why := uploadOnce(t, arm.codec, storedOf[arm.name], sentOf[arm.name][at%count], sumsOf[arm.name])
					walls[at] = time.Since(started)
					mu.Lock()
					defer mu.Unlock()
					got[at%count] = text
					whys[why]++
				}
				if load.paced {
					second := time.Second / time.Duration(load.writers)
					for at := range walls {
						started := begun.Add(time.Duration(w.Int64N(int64(second) * int64(len(walls)))))
						running.Go(func() {
							time.Sleep(time.Until(started))
							upload(at, started)
						})
					}
				} else {
					for range load.writers {
						running.Go(func() {
							for at := int(next.Add(1)) - 1; at < len(walls); at = int(next.Add(1)) - 1 {
								upload(at, time.Now())
							}
						})
					}
				}
				running.Wait()
				rate := float64(len(walls)) / time.Since(begun).Seconds()
				calls := timed.calls.Load()
				fmt.Printf("%-34s %-30s %s  %s  %7.1f uploads/s  %d calls of %.2f ms  %v\n", document.name, load.name, arm.name, measured(walls), rate, calls, float64(timed.inside.Load())/1e6/float64(max(calls, 1)), whys)
				results[arm.name] = got
			}
		}
		differ := 0
		for index := range count {
			if results["go    "][index] != results["editor"][index] {
				if differ++; differ <= 2 {
					fmt.Printf("differ: %s\n", apart(results["go    "][index], results["editor"][index]))
				}
			}
		}
		fmt.Printf("%-34s %d of %d texts differ\n", document.name, differ, count)
	}
}

func uploadOnce(t *testing.T, codec doctext.Codec, stored *pmdoc.RenderedDocument, text string, sums [][]byte) (string, string) {
	reading, err := docupload.Read(t.Context(), codec, stored, text, func() ([][]byte, error) { return sums, nil })
	if err != nil {
		t.Error(err)
		return "", "error"
	}
	document, err := reading.Document(stored, stored.Tree)
	if err != nil {
		t.Error(err)
		return "", "refused"
	}
	rendered, err := document.Rendered(t.Context(), codec, stored)
	if err != nil {
		t.Error(err)
		return "", "no text"
	}
	if reading.Why != "" {
		return rendered.Markdown, "whole: " + reading.Why
	}
	return rendered.Markdown, fmt.Sprintf("%d changes", len(document.Changes))
}
