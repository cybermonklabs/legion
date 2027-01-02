package main

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

type uploadDocument struct {
	name     string
	markdown string
	target   func(s *subject, block int) bool
	// own says that the document is stored as the engine writes it, and not as the Go copy does.
	own bool
}

func longerThan(size int) func(s *subject, block int) bool {
	return func(s *subject, block int) bool { return len(s.text(block)) >= size }
}

func uploadDocuments() []uploadDocument {
	const mib = 1<<20 - 2048
	w := &writer{random: rand.New(rand.NewPCG(10564, 30)), plan: true}
	var out []uploadDocument
	for _, size := range []int{7 << 10, 68 << 10, 308 << 10, mib} {
		markdown, _ := documentAround(w.paragraph(1000), size, w)
		out = append(out, uploadDocument{fmt.Sprintf("plan, %d KB", size>>10), markdown, longerThan(100), false})
	}
	markdown, _ := documentAround(w.paragraph(640_000), mib, w)
	out = append(out, uploadDocument{"1 MiB, a paragraph of 640 KB", markdown, longerThan(600_000), false})
	var long []string
	for size := 50_000; size <= 100_000; size += 10_000 {
		long = append(long, w.paragraph(size), w.paragraph(400))
	}
	markdown, _ = documentAround(strings.Join(long, "\n\n"), mib, w)
	out = append(out, uploadDocument{"1 MiB, paragraphs of 50 to 100 KB", markdown, longerThan(50_000), false})
	rows := []string{"| Name | What it says | Where |", "| --- | --- | --- |"}
	for range 1000 {
		rows = append(rows, "| "+w.words(2)+" | "+strings.TrimSuffix(w.paragraph(500), ".")+" | `"+w.word()+"` |")
	}
	markdown, _ = documentAround(strings.Join(rows, "\n"), mib, w)
	out = append(out, uploadDocument{"1 MiB, a table of 1,000 rows", markdown, func(s *subject, block int) bool { return s.tree.Children[block].Type == "table" }, false})
	var tasks []string
	for size := 50_000; size <= 150_000; size += 20_000 {
		var inner []string
		for length := 0; length < size; {
			next := w.paragraph(300 + w.random.IntN(6000))
			inner = append(inner, next)
			length += len(next) + 2
		}
		tasks = append(tasks, fmt.Sprintf(":::plan_task{#t%d}\n%s\n:::", len(tasks)+1, strings.Join(inner, "\n\n")), w.paragraph(400))
	}
	markdown, _ = documentAround(strings.Join(tasks, "\n\n"), mib, w)
	return append(out, uploadDocument{"1 MiB, typed blocks of 50 to 150 KB", markdown, longerThan(50_000), false})
}

// signs are words with a sign that the engine's writer may write with a backslash and without one.
var signs = []func(w *writer) string{
	func(w *writer) string { return "[" + w.word() + "]" },
	func(w *writer) string { return w.word() + "[0]" },
	func(w *writer) string { return w.word() + "_" + w.word() },
	func(w *writer) string { return "_" + w.word() },
	func(w *writer) string { return "2*3" },
	func(w *writer) string { return "* " + w.word() },
	func(w *writer) string { return "**" + w.words(2) + "**" },
	func(w *writer) string { return "`" + w.word() + "_" + w.word() + "`" },
}

// smallDocuments are documents of 68 KB whose changed paragraphs are read whole. In one of two these
// hold signs, one in every ten words. The last ones are stored as the engine writes them.
func smallDocuments() []uploadDocument {
	w := &writer{random: rand.New(rand.NewPCG(10564, 32))}
	var out []uploadDocument
	for _, size := range []int{1000, 2000, 4000, 600} {
		for _, with := range []bool{false, true} {
			var blocks []string
			for range 12 {
				words := strings.Fields(w.paragraph(size - 100))
				for at := 5; with && at < len(words); at += 10 {
					words[at] = signs[w.random.IntN(len(signs))](w)
				}
				blocks = append(blocks, strings.Join(words, " "), w.paragraph(400))
			}
			markdown, _ := documentAround(strings.Join(blocks, "\n\n"), 68<<10, w)
			name := fmt.Sprintf("paragraphs of %d bytes", size)
			if with {
				name += ", with signs"
			}
			out = append(out, uploadDocument{name, markdown, longerThan(size * 8 / 10), false})
		}
	}
	for _, d := range slices.Clone(out) {
		if strings.HasSuffix(d.name, "with signs") {
			d.name, d.own = d.name+", stored in its own spelling", true
			out = append(out, d)
		}
	}
	return out
}

// firstChanges are documents of 1 MiB with one large block that has signs in the Go copy's spelling, so that
// every change of it is the first one.
func firstChanges() []uploadDocument {
	w := &writer{random: rand.New(rand.NewPCG(10564, 34))}
	signed := func(size int) string {
		words := strings.Fields(w.paragraph(size))
		for at := 5; at < len(words); at += 10 {
			words[at] = signs[w.random.IntN(len(signs))](w)
		}
		return strings.Join(words, " ")
	}
	var out []uploadDocument
	for _, size := range []int{192, 260, 695} {
		markdown, _ := documentAround(signed(size*960), 1<<20-2048, w)
		out = append(out, uploadDocument{fmt.Sprintf("a paragraph of %d KB, its first change", size), markdown, longerThan(size * 900), false})
		lists := make([]string, 0, size/20)
		for length := 0; length < size*960; length += len(lists[len(lists)-1]) {
			lists = append(lists, signed(40_000))
		}
		markdown, _ = documentAround("- "+strings.Join(lists, "\n- "), 1<<20-2048, w)
		out = append(out, uploadDocument{fmt.Sprintf("a list of %d KB with paragraphs of 40 KB, its first change", size), markdown, longerThan(size * 900), false})
	}
	return out
}

var (
	plainWord  = regexp.MustCompile(` [a-z]+( [a-z]+){2,}`)
	markedWord = regexp.MustCompile("\\*\\*[a-z]+( [a-z]+)*\\*\\*|`[a-z_]+`|\\[[a-z]+( [a-z]+)*\\]\\(")
	rowText    = regexp.MustCompile(`(?m)^\|.*\|$`)
)

func at(random *rand.Rand, text string, form *regexp.Regexp) (from, to int, ok bool) {
	start := random.IntN(max(len(text)-400, 1))
	found := form.FindStringIndex(text[start:])
	if found == nil {
		if found = form.FindStringIndex(text); found == nil {
			return 0, 0, false
		}
		start = 0
	}
	return start + found[0], start + found[1], true
}

// rewritten is a block with one change of the kind that an agent's upload makes, and its name.
func (w *writer) rewritten(text string) (string, string) {
	from, to, ok := at(w.random, text, plainWord)
	if !ok {
		return text + " " + w.words(3), "more at the end"
	}
	words := strings.Split(text[from+1:to], " ")
	first := w.random.IntN(len(words) - 1)
	last := min(first+1+w.random.IntN(3), len(words))
	put := func(next ...string) string {
		kept := slices.Concat(words[:first], next, words[last:])
		return text[:from+1] + strings.Join(kept, " ") + text[to:]
	}
	isTable := strings.HasPrefix(text, "|")
	switch kind := w.random.IntN(20); {
	case kind < 8:
		return put(w.words(1+w.random.IntN(3)) + "s"), "other words"
	case kind < 12:
		return put(words[first], w.words(4)+" `"+w.word()+"_"+w.word()+"` and **"+w.words(2)+"**, "+w.words(3)+","), "more words, with code and bold"
	case kind < 14:
		return put(words[first], "see [the "+w.word()+"](dispatch://ITEM-"+fmt.Sprint(w.random.IntN(9000))+")"), "a new link"
	case kind < 16 && first > 0:
		return put(), "fewer words"
	case kind == 16 && isTable:
		rows := rowText.FindAllStringIndex(text, -1)
		row := rows[2+w.random.IntN(len(rows)-2)]
		if w.random.IntN(2) == 0 {
			return text[:row[0]-1] + text[row[1]:], "a row less"
		}
		return text[:row[1]] + "\n| " + w.word() + " | " + w.words(9) + " | `" + w.word() + "` |" + text[row[1]:], "a row more"
	case kind == 16:
		body, typed := strings.CutSuffix(text, "\n:::")
		end := map[bool]string{true: "\n:::"}[typed]
		return body + " " + w.words(9) + "." + end, "more at the end"
	case kind == 17:
		return put("**" + words[first] + "**"), "a word made bold"
	default:
		from, to, ok := at(w.random, text, markedWord)
		if !ok {
			return put(w.word() + "s"), "other words"
		}
		inner := strings.Trim(text[from:to], "*`[](")
		return text[:from] + strings.Replace(text[from:to], inner, inner+"s", 1) + text[to:], "a word in a mark"
	}
}

// measureUploads times uploads that change one block, in one process, which is one start of it.
func measureUploads(engine *mdengine.Engine, documents []uploadDocument, only string, start, count int, compare bool) {
	w := &writer{random: rand.New(rand.NewPCG(uint64(start), 31)), plan: true}
	arms := []struct {
		name string
		r    reader
	}{{"engine", engineReader{engine}}, {"go 1", goReader{}}, {"go 2", goReader{}}}
	for index, d := range documents {
		if only != "" && !strings.Contains(","+only+",", fmt.Sprintf(",%d,", index+1)) {
			continue
		}
		s := newSubject(d.markdown)
		if d.own {
			got := engineReader{engine}.read(d.markdown, newClock())
			check(got.err)
			s = subjectFrom(got.blocks, got.texts)
		}
		var targets []int
		for block := range s.tops {
			if d.target(s, block) && s.tree.Children[block].Type != "heading" {
				targets = append(targets, block)
			}
		}
		if start == 0 {
			fmt.Printf("DOCUMENT %d, %s: bytes=%d blocks=%d, changes in %d of them\n", index+1, d.name, len(s.rendered.Markdown), len(s.tops), len(targets))
		}
		samples := map[string][]sample{}
		first := map[string]time.Duration{}
		kinds, differ, whys, cut, asGiven := map[string]int{}, map[string]int{}, map[string]int{}, 0, 0
		slow := map[string]time.Duration{}
		for turn := range count + 1 {
			block := targets[w.random.IntN(len(targets))]
			next, kind := w.rewritten(s.text(block))
			text := s.withText(block, next)
			kinds[kind]++
			results := map[string]uploaded{}
			for at := range arms {
				arm := arms[(at+turn)%len(arms)]
				runtime.GC()
				took := timed(func(c *clock) { results[arm.name] = s.uploadParts(arm.r, text, largeNeighbour, "", c) })
				if results[arm.name].err != nil {
					whys[arm.name+" refuses: "+kind]++
				}
				if turn == 0 {
					first[arm.name] = took.wall
					continue
				}
				samples[arm.name] = append(samples[arm.name], took)
				if arm.name == "engine" {
					slow[kind] = max(slow[kind], took.wall)
				}
			}
			if results["engine"].markdown == text {
				asGiven++
			}
			if results["engine"].cut > 0 {
				cut++
			} else {
				whys["no piece: "+kind]++
			}
			for _, arm := range arms {
				if why := results[arm.name].whole; why != "" {
					whys[arm.name+" reads the whole text: "+why]++
				}
			}
			if difference := sameUpload(results["engine"], results["go 1"]); difference != "" {
				differ["the engine and the Go copy: "+difference]++
			}
			if compare {
				for _, arm := range arms[:2] {
					if difference := sameUpload(s.uploadWhole(arm.r, text, newClock()), results[arm.name]); difference != "" {
						differ[arm.name+", parts and whole text: "+difference]++
					}
				}
			}
		}
		p95 := map[string]float64{}
		for _, arm := range arms {
			walls := make([]time.Duration, 0, count)
			for _, one := range samples[arm.name] {
				walls = append(walls, one.wall)
			}
			slices.Sort(walls)
			p95[arm.name] = ms(percentile(walls, 95))
			fmt.Printf("START %d | %d | %s | first %.2f | p50 %.2f | p95 %.2f | max %.2f\n", index+1, start, arm.name, ms(first[arm.name]), ms(percentile(walls, 50)), p95[arm.name], ms(percentile(walls, 100)))
			report(fmt.Sprintf("upload %d, start %d", index+1, start), arm.name, samples[arm.name])
		}
		tell("VALUE", field{"kind", word("upload")}, field{"doc", index + 1}, field{"start", start}, field{"value", p95["engine"] - (p95["go 1"]+p95["go 2"])/2}, field{"control", p95["go 1"] - p95["go 2"]})
		fmt.Printf("ANSWERS upload %d, start %d: %d uploads, %d from a piece or rows, %d come out as they were given; kinds %v; %v; compared with the whole text: %v; differ: %v; slowest of a kind: %v\n", index+1, start, count+1, cut, asGiven, kinds, whys, compare, differ, slow)
	}
}
