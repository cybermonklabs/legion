package pmdoc

// Scratch for INFRA-7437's near-bound timing (spec v8): an experimental work bound on one write's
// spelling, and the crafted documents it is timed on. It is never merged.

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ZZBoundReport is what the bound saw over one write (ZZBoundStart to ZZBoundEnd).
type ZZBoundReport struct {
	On                                   bool
	Calls                                int
	Base, Limit                          uint64
	Unit, UnitAtStop                     uint64
	Stopped                              bool
	StoppedBlocks, StoppedRestores, Fits int
	Readings, FirstReadings              int
}

var zz struct {
	on, started            bool
	base, mult             int
	at                     time.Time
	start, firstSum, limit uint64
	seen                   map[*Node]bool
	report                 ZZBoundReport
}

// ZZBoundStart opens one write's budget over base, the whole document's first-choice bytes, which
// the caller measures before the write: mult × base + 16 KiB. The environment variable ZZ_NO_BOUND
// turns the stop off and keeps the count.
func ZZBoundStart(base int) { ZZBoundStartMult(base, 112) }

// ZZBoundStartMult is ZZBoundStart with the bound's multiplier given.
func ZZBoundStartMult(base, mult int) {
	zz.on, zz.started, zz.base, zz.mult = true, false, base, mult
	zz.seen = map[*Node]bool{}
	zz.report = ZZBoundReport{On: os.Getenv("ZZ_NO_BOUND") == ""}
}

// ZZMults are the multipliers of ZZ_MULTS, comma-separated, or of fallback.
func ZZMults(fallback string) ([]int, error) {
	spec := os.Getenv("ZZ_MULTS")
	if spec == "" {
		spec = fallback
	}
	var mults []int
	for entry := range strings.SplitSeq(spec, ",") {
		mult, err := strconv.Atoi(entry)
		if err != nil || mult < 0 {
			return nil, fmt.Errorf("multiplier %q: %v", entry, err)
		}
		mults = append(mults, mult)
	}
	return mults, nil
}

// ZZBoundEnd closes the write's budget and reports it.
func ZZBoundEnd() ZZBoundReport {
	zzFinish()
	report := zz.report
	zz.on, zz.started, zz.seen = false, false, nil
	return report
}

func zzWork() uint64 { return spellRenderWork.Load() + spellParseWork.Load() }

// zzBegin starts the budget at the write's first spelling call and counts the call.
func zzBegin() {
	if !zz.on {
		return
	}
	zz.report.Calls++
	if os.Getenv("ZZ_STACKS") != "0" {
		var callers []string
		pcs := make([]uintptr, 12)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
		for frame, more := frames.Next(); more; frame, more = frames.Next() {
			name := frame.Function[strings.LastIndex(frame.Function, "/")+1:]
			if strings.HasPrefix(name, "testing.") {
				break
			}
			callers = append(callers, name)
		}
		since := time.Duration(0)
		if zz.started {
			since = time.Since(zz.at).Round(time.Millisecond)
		}
		fmt.Printf("ZZCALL %d unit=%d since=%v: %s\n", zz.report.Calls, zzUnit(), since, strings.Join(callers, " < "))
	}
	if zz.started {
		return
	}
	zz.at = time.Now()
	zz.started = true
	zz.start, zz.firstSum = zzWork(), 0
	zz.limit = uint64(zz.mult)*uint64(zz.base) + 16*1024
	zz.report.Base, zz.report.Limit = uint64(zz.base), zz.limit
}

func zzUnit() uint64 {
	if !zz.started {
		return 0
	}
	return zzWork() - zz.start - zz.firstSum
}

func zzFinish() {
	if zz.on && zz.started {
		zz.report.Unit = max(zz.report.Unit, zzUnit())
	}
}

// zzOver reports whether the write's work passed its limit, with the stop on.
func zzOver() bool {
	if !zz.on || !zz.started {
		return false
	}
	unit := zzUnit()
	if unit <= zz.limit {
		return false
	}
	if !zz.report.Stopped {
		zz.report.Stopped, zz.report.UnitAtStop = true, unit
		if os.Getenv("ZZ_STACKS") != "0" {
			fmt.Printf("ZZSTOP call=%d unit=%d since=%v\n", zz.report.Calls, unit, time.Since(zz.at).Round(time.Millisecond))
		}
	}
	return zz.report.On
}

// zzFirstReading keeps a block's first write and reading out of the unit.
func zzFirstReading(block *Node, before uint64) {
	if !zz.on || !zz.started || zz.seen[block] {
		return
	}
	zz.seen[block] = true
	zz.report.FirstReadings++
	zz.firstSum += zzWork() - before
}

// zzCountReading counts a block's reading.
func zzCountReading() {
	if zz.on && zz.started {
		zz.report.Readings++
	}
}

// zzStopBlock takes the culprits of a misreading block to their nearest spelling.
func (b *blockSpeller) zzStopBlock(verdict blockVerdict) {
	b.zzStopped = true
	zz.report.StoppedBlocks++
	for _, index := range b.culprits(verdict) {
		n := b.nodes[index]
		if nearest := slices.IndexFunc(n.ladder, func(r rung) bool { return r >= rungNearest }); nearest >= 0 && n.at < nearest {
			n.at = nearest
		}
	}
}

// zzSource is seededSource, the generator's splitmix64.
type zzSource struct{ state uint64 }

func (s *zzSource) intn(n int) int {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

func zzPick(s *zzSource, choices []string) string { return choices[s.intn(len(choices))] }

// ZZCraftedParagraph is the crafted paragraph of comments 48e5675a and f382b4ba: 300 candidates,
// each a titled link, a code span or an HTML value that conflict, beside text, from seed 11.
func ZZCraftedParagraph() *Node {
	source := zzSource{state: 11}
	titles := []string{"a\n<span>\n+ b", "a\n# b", "a\n10. b", "a\n```\nb", "a\n|-|-|\nb", "a\n- b"}
	codes := []string{"&\n``", "a\n```\nb", "x\n|-|-|\ny", "a``b", "a\n~~~", "```", "x\n|-|\ny\nz", "a | b\n|-|-|\nc"}
	htmls := []string{"<span>", "<b>\n</b>", "<pre title=\"a\n```\">", "<x\n# b>", "<a\n|-|-|\nb=\"c\">", "#\n", "<br>", "~~~"}
	texts := []string{" w ", " a | b ", " ", "x", " \\` ", "!", " *a* "}
	var nodes []*Node
	for range 300 {
		nodes = append(nodes, &Node{Type: "text", Text: zzPick(&source, texts)})
		switch source.intn(3) {
		case 0:
			nodes = append(nodes, &Node{Type: "text", Text: "x", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://u.test"), Title: Some(zzPick(&source, titles))}}}}})
		case 1:
			nodes = append(nodes, &Node{Type: "text", Text: zzPick(&source, codes), Marks: []Mark{{Type: "inlineCode"}}})
		default:
			nodes = append(nodes, &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(zzPick(&source, htmls))}}})
		}
	}
	nodes = append(nodes, &Node{Type: "text", Text: " end"})
	return &Node{Type: "paragraph", Children: nodes}
}

// ZZPlainParagraph is a plain paragraph of filler text, 358 bytes written.
func ZZPlainParagraph() *Node {
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: strings.TrimSpace(strings.Repeat("filler text ", 30))}}}
}

// ZZDocument is crafted crafted paragraphs, each after plain plain paragraphs, block ids stamped.
func ZZDocument(crafted, plain int) *Node {
	var blocks []*Node
	for range crafted {
		for range plain {
			blocks = append(blocks, ZZPlainParagraph())
		}
		blocks = append(blocks, ZZCraftedParagraph())
	}
	doc := &Node{Type: "doc", Children: blocks}
	EnsureBlockIDs(doc)
	return doc
}

// ZZFirstChoice is the document's first-choice rendering, as the bound's base counts it.
func ZZFirstChoice(doc *Node) (string, error) {
	r, err := writeDocument(doc, maxSpanCells, false, renderSpelled, &spellRungs{})
	if err != nil {
		return "", err
	}
	return r.b.String(), nil
}

// ZZBoundRow is a document the near-bound timing writes.
type ZZBoundRow struct {
	Name           string
	Tree           *Node
	Crafted, Plain int
}

// ZZBoundRows are the documents of the timing, one for each entry of spec (ZZ_ROWS, comma-separated):
// near:<k> is a document whose first choice is a few KiB under MaxDocumentBytes, holding k crafted
// paragraphs among plain ones, and copies:<k> is k crafted paragraphs alone.
func ZZBoundRows(spec string) ([]ZZBoundRow, error) {
	if spec == "" {
		spec = "near:25,near:40,copies:47"
	}
	one, err := ZZFirstChoice(ZZDocument(1, 0))
	if err != nil {
		return nil, err
	}
	var rows []ZZBoundRow
	for entry := range strings.SplitSeq(spec, ",") {
		kind, count, _ := strings.Cut(entry, ":")
		k, err := strconv.Atoi(count)
		if err != nil || k < 1 {
			return nil, fmt.Errorf("row %q: %v", entry, err)
		}
		switch kind {
		case "near":
			plain := (MaxDocumentBytes - 6*1024 - k*(len(one)+2)) / (len(ZZPlainParagraph().Children[0].Text) + 2) / k
			tree := ZZDocument(k, plain)
			tree.Children = append([]*Node{zzBlankEmptyCode()}, tree.Children...)
			EnsureBlockIDs(tree)
			rows = append(rows, ZZBoundRow{Name: fmt.Sprintf("near the byte bound, %d crafted", k), Tree: tree, Crafted: k, Plain: plain * k})
		case "copies":
			rows = append(rows, ZZBoundRow{Name: fmt.Sprintf("%d copies", k), Tree: ZZDocument(k, 0), Crafted: k})
		default:
			return nil, fmt.Errorf("row %q: unknown kind", entry)
		}
	}
	return rows, nil
}
