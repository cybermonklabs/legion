package api

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"testing"
	"time"
)

// TestTesterCounts counts, from the generator alone, the embedded texts of database S by kind,
// project and past time.
func TestTesterCounts(t *testing.T) {
	zzNow = true
	counts := zzCountsNow
	counts.asks, counts.askAnswers, counts.askEdits, counts.askResolutions = 32_000, 23_700, 14_600, 8_150
	counts.messages, counts.messageAnswers = 51_200, 7_600
	counts.issueWindows, counts.askWindows, counts.messageWindows = 30_000, 54_000, 102_000
	corpus := newAsOfSyntheticCorpus(t, counts.scaled(zzScale(t)))
	kinds := corpus.windowKinds()
	held := map[string]map[string][]int64{}
	source := rand.NewPCG(0, 0)
	random := rand.New(source)
	place := 0
	vector := make([]byte, 4)
	for _, kind := range kinds {
		held[kind.kind] = map[string][]int64{}
		for index := range kind.count {
			source.Seed(asOfSyntheticSeed, asOfSyntheticWindowStream+uint64(place))
			place++
			window := kind.window(index%kind.owners, index/kind.owners+1, random)
			row := corpus.windowRow(random, kind.kind, window, "", vector)
			held[kind.kind][row[11].(string)] = append(held[kind.kind][row[11].(string)], row[7].(time.Time).UnixMicro())
		}
	}
	fmt.Printf("ZZCOUNT %d events, %d texts\n", len(corpus.events), place)
	at := func(percent int) time.Time {
		return time.UnixMicro(corpus.events[len(corpus.events)*percent/100].at).UTC()
	}
	largest, most := "", 0
	for project, texts := range held["ask_part"] {
		if len(texts) > most {
			largest, most = project, len(texts)
		}
	}
	newest := time.UnixMicro(corpus.events[len(corpus.events)-1].at).UTC()
	cuts := []struct {
		name string
		at   time.Time
	}{{"10%", at(10)}, {"early", at(25)}, {"30%", at(30)}, {"middle", at(50)}, {"55%", at(55)}, {"60%", at(60)}, {"65%", at(65)}, {"70%", at(70)}, {"75%", at(75)},
		{"80%", at(80)}, {"85%", at(85)}, {"90%", at(90)}, {"95%", at(95)}, {"recent", newest.Add(-time.Hour)}, {"8 minutes", newest.Add(-8 * time.Minute)}, {"all", newest.Add(time.Hour)}}
	for _, kind := range []string{"issue", "ask_part", "message_block"} {
		every := []int64{}
		for _, texts := range held[kind] {
			slices.Sort(texts)
			every = append(every, texts...)
		}
		slices.Sort(every)
		until := func(texts []int64, cut time.Time) int {
			return sort.Search(len(texts), func(i int) bool { return texts[i] > cut.UnixMicro() })
		}
		for _, cut := range cuts {
			fmt.Printf("ZZCOUNT %s %s %s %s: %d of its texts, %d of every project\n", largest, kind, cut.name, cut.at.Format("2006-01-02T15:04:05.000000Z"), until(held[kind][largest], cut.at), until(every, cut.at))
		}
		type sized struct {
			project string
			texts   int
		}
		var all []sized
		for project, texts := range held[kind] {
			all = append(all, sized{project, len(texts)})
		}
		slices.SortFunc(all, func(a, b sized) int { return b.texts - a.texts })
		fmt.Printf("ZZCOUNT %s of the projects, all of them: %v\n", kind, all[:min(len(all), 6)])
	}
}
