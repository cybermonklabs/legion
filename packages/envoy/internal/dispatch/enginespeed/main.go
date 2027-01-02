// Package main times the editor's Markdown code in V8 beside pmdoc, in one process, in turns.
package main

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func main() {
	mode := flag.String("mode", "paragraph", "answers, paragraph, batches, blocks, borders, kinds, parts, uploads, small uploads, first changes, new documents, table, heap, first calls, choose, spell, real edits, real uploads, real edits and uploads, real replay, real refusals, real spellings, real sizes, twin, verdict")
	sizes := flag.String("sizes", "2000,10000,27000,50000,100000,640000", "paragraph sizes in bytes")
	around := flag.Int("document", 1<<20, "document size in bytes")
	count := flag.Int("n", 200, "changes for each case")
	skip := flag.String("skip", "", "a rule of the changed parts to leave out: definitions, colons, lists, neighbours")
	seed := flag.Uint64("seed", 1, "seed of the generated uploads")
	show := flag.Int("show", 3, "differing texts to print")
	raw := flag.String("raw", "", "file of every time taken")
	start := flag.Int("start", 0, "the running number of this start of the process")
	calls := flag.Int("calls", 50, "the least number of calls of each copy for one real document")
	goEdits := flag.Int("go", 10, "how many real edits of each document the Go copy also makes")
	compare := flag.Bool("compare", false, "hold each answer against the whole block and the whole document")
	plant := flag.Bool("plant", false, "spoil each answer before it is compared")
	heap := flag.Uint64("heap", 128, "the heap limit of one instance in MiB")
	instances := flag.Int("instances", 6, "how many instances of V8 the engine keeps")
	warmth := flag.Int("warm", 40, "how many uploads, readings and edits each instance makes before the first call that counts")
	cpu := flag.Duration("cpu", 33*time.Second, "the processor time that one call may take")
	documents := flag.String("documents", "", "the running numbers of the generated documents to upload, or all")
	every := flag.Bool("every", false, "take the newest versions with all that they changed")
	table := flag.String("table", "", "the file of uploads for the mode table")
	shapes := flag.String("shapes", "", "the changes of the mode twin: bytes of the block/of the paragraph/from the first change to the last/changed/places/growth/1 if the number of blocks changed, with commas between them")
	flag.IntVar(&near, "near", near, "how many bytes may stand between two changed places that are cut as one piece")
	flag.IntVar(&windowsFrom, "from", windowsFrom, "the size in bytes from which the engine writes a paragraph with every backslash, and from which a stretch of it is handed over")
	only := flag.String("kind", "", "words in the names of the kinds to compare, or all")
	profile := flag.String("profile", "", "the file for a profile of the processor's time, the warm-up included")
	setting := flag.String("v8", strings.Join(mdengine.V8Flags, ","), "the flags of V8 with a comma between them, or none")
	flag.BoolVar(&pageMarks, "marks", false, "put comments, suggestions and authors on the changed blocks of real documents and twins, for the uploads")
	flag.Parse()
	if *mode == "verdict" {
		tellVerdicts(os.Stdin)
		return
	}
	private = strings.HasPrefix(*mode, "real") || *mode == "spell"
	mdengine.V8Flags = nil
	if *setting != "none" {
		mdengine.V8Flags = strings.Split(*setting, ",")
	}
	if *mode != "spell" && *mode != "choose" {
		for one := range strings.SplitSeq(*setting, ",") {
			fmt.Printf("SETTING start=%d v8=%s\n", *start, strings.ReplaceAll(strings.TrimLeft(one, "-"), "-", "_"))
		}
	}
	defer guarded()
	if *profile != "" {
		file, err := os.Create(*profile)
		check(err)
		check(pprof.StartCPUProfile(file))
		defer pprof.StopCPUProfile()
	}
	if *raw != "" {
		var err error
		rawFile, err = os.Create(*raw)
		check(err)
		defer rawFile.Close()
	}
	if *mode == "choose" {
		private = true
		choose(os.Stdin, *every)
		return
	}
	engine := newEngine(mdengine.Config{Instances: *instances, HeapLimit: *heap << 20, CPULimit: *cpu, Clock: true, Edit: everyEscapeFrom(windowsFrom)})
	defer engine.Close()
	switch *mode {
	case "paragraph":
		for _, plan := range []bool{false, true} {
			for _, size := range strings.Split(*sizes, ",") {
				bytes, err := strconv.Atoi(size)
				check(err)
				measureParagraph(engine, plan, bytes, *around, *count)
			}
		}
	case "batches":
		engine.Close()
		one := newEngine(mdengine.Config{Instances: 1, HeapLimit: *heap << 20, Clock: true})
		defer one.Close()
		four := newEngine(mdengine.Config{Instances: 4, HeapLimit: *heap << 20, Clock: true})
		defer four.Close()
		for _, plan := range []bool{false, true} {
			for _, changes := range []int{20, 60} {
				measureBatches(one, four, plan, changes, *around, *count)
			}
		}
	case "parts":
		compareUploads(engine, *count, *skip, *seed, *show)
	case "cuts":
		compareCuts(engine, "internal/dispatch/pmdoc/testdata", *count, *seed, *show)
	case "spell":
		histories, _ := readHistories(os.Stdin, *every)
		spellAll(engine, *instances, histories)
	case "real edits", "real uploads", "real edits and uploads":
		firstCall(engine, *start)
		warmUp(engine, *instances, *warmth)
		r := &realRun{engine: engine, start: *start, calls: *calls, compare: *compare, plant: *plant, goEdits: *goEdits}
		histories, given := readHistories(os.Stdin, false)
		r.given = given
		r.run(histories, strings.Contains(*mode, "edits"), strings.Contains(*mode, "uploads"))
	case "twin":
		firstCall(engine, *start)
		warmUp(engine, *instances, *warmth)
		doc, err := strconv.Atoi(*documents)
		check(err)
		r := &realRun{engine: engine, start: *start, calls: *calls, compare: *compare, plant: *plant, goEdits: *goEdits}
		r.run([]*history{twinHistory(doc, *around, shapesOf(*shapes))}, true, true)
	case "real refusals":
		histories, _ := readHistories(os.Stdin, false)
		for _, h := range histories {
			tellRefusals(engine, h)
		}
	case "real spellings":
		histories, _ := readHistories(os.Stdin, false)
		for _, h := range histories {
			tellSpellings(engine, h)
		}
	case "real sizes":
		next := versionsOf(os.Stdin)
		for v, ok := next(); ok; v, ok = next() {
			tellSize(v)
		}
	case "real replay":
		warmUp(engine, *instances, *warmth)
		histories, given := readHistories(os.Stdin, true)
		r := &realRun{engine: engine, start: *start, given: given}
		for _, h := range histories {
			r.replay(h)
		}
	case "table":
		compareTable(engine, *table)
	case "answers":
		compareAnswers(engine, "internal/dispatch/pmdoc/testdata", "internal/dispatch/enginespeed/answers.ts", "internal/dispatch/mdengine/engine.js", *count)
	case "first calls":
		engine.Close()
		measureFirstCalls(*heap<<20, *count)
	case "new documents":
		warmUp(engine, *instances, *warmth)
		measureNew(engine, *start, *count)
	case "uploads":
		firstCall(engine, *start)
		warmUp(engine, *instances, *warmth)
		measureUploads(engine, uploadDocuments(), *documents, *start, *count, *compare)
	case "small uploads":
		firstCall(engine, *start)
		warmUp(engine, *instances, *warmth)
		measureUploads(engine, smallDocuments(), *documents, *start, *count, *compare)
	case "first changes":
		firstCall(engine, *start)
		warmUp(engine, *instances, *warmth)
		measureUploads(engine, firstChanges(), *documents, *start, *count, *compare)
	case "heap":
		engine.Close()
		measureHeap()
	case "blocks":
		compareBlocks(engine, *count, *seed, *show, false, nil)
	case "borders":
		compareBlocks(engine, *count, *seed, *show, true, nil)
	case "kinds":
		compareKinds(engine, *count, *seed, *show, *only)
	case "equal":
		compareEqual(engine, *count, *seed, *show)
	case "places":
		comparePlaces(engine, *count, *seed, *show, *only)
	default:
		panic("no such mode " + *mode)
	}
}

func phrasesOf(text string) []string {
	var phrases []string
	words := strings.Split(text, " ")
	for index, word := range words[:len(words)-1] {
		if strings.HasPrefix(word, "mark") && len(word) == 9 {
			phrases = append(phrases, word+" "+words[index+1])
		}
	}
	return phrases
}

func measureParagraph(engine *mdengine.Engine, plan bool, size, around, count int) {
	w := &writer{random: rand.New(rand.NewPCG(10564, uint64(size))), plan: plan}
	long := w.paragraph(size)
	markdown, _ := documentAround(long, around, w)
	s := newSubject(markdown)
	block := 0
	for index := range s.tops {
		if len(s.text(index)) > len(s.text(block)) || index == 0 {
			if s.tree.Children[index].Type == "paragraph" && strings.HasPrefix(s.text(index), long[:14]) {
				block = index
			}
		}
	}
	name := fmt.Sprintf("%s %d", map[bool]string{false: "prose", true: "plan"}[plan], size)
	fmt.Printf("DOCUMENT %s: bytes=%d blocks=%d paragraph=%d\n", name, len(s.rendered.Markdown), len(s.tops), len(s.text(block)))
	phrases := phrasesOf(s.text(block))
	samples := map[string][]sample{}
	differ, uncovered := map[string]int{}, map[string]int{}
	const warm = 10
	if size > 200_000 {
		count = min(count, 60)
	}
	for turn := range count + warm {
		phrase := strings.TrimRight(phrases[w.random.IntN(len(phrases))], ".")
		ch := change{block: block, find: phrase, with: phrase[:10] + w.word() + "s"}
		results := map[string]edited{}
		arms := []string{"engine, whole paragraph", "go 1", "engine, a piece", "go 2"}
		for index := range arms {
			arm := arms[(index+turn)%len(arms)]
			runtime.GC()
			why := ""
			took := timed(func(c *clock) {
				switch arm {
				case "engine, whole paragraph", "engine, a piece":
					text, blocks, pieces := s.blockEdits(engine, 1, arm == "engine, whole paragraph", []change{ch}, c)
					results[arm] = edited{text, blocks[0]}
					if arm == "engine, a piece" && pieces == 0 {
						why = "the whole paragraph is read"
					}
				default:
					results[arm] = s.goEdit(ch, c)
				}
			})
			if why != "" {
				uncovered[why]++
				continue
			}
			if turn >= warm {
				samples[arm] = append(samples[arm], took)
			}
		}
		for arm, got := range results {
			want := results["go 1"]
			if got.markdown == "" {
				continue
			}
			if got.markdown != want.markdown {
				differ[arm+": text"]++
			}
			if !got.block.Equal(want.block) {
				differ[arm+": tree"]++
			}
		}
	}
	for _, arm := range []string{"engine, whole paragraph", "go 1", "go 2", "engine, a piece"} {
		report(name, arm, samples[arm])
	}
	fmt.Printf("ANSWERS %s: of %d changes, other than the Go copy: %v; no piece: %v\n", name, count+warm, differ, uncovered)
}
