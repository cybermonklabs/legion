package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"testing"
)

// A throwaway probe, never committed: does the upload of "quoted item opening with code" (a row of
// TestIndentedCodeKeepsTheWhitespaceLinesTheEngineKeeps) ever read back otherwise, serially after
// other reads and writes on the same isolate, or beside them on other goroutines?

const zzQuoted = "> -       x\n>       \n>   b\n"

func zzInputs(t *testing.T) []string {
	var inputs []string
	files, _ := filepath.Glob("testdata/corpus/*.md")
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err == nil {
			inputs = append(inputs, string(data))
		}
	}
	source, err := os.ReadFile("indented_code_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`markdown: ("(?:[^"\\]|\\.)*")`).FindAllSubmatch(source, -1) {
		if text, err := strconv.Unquote(string(match[1])); err == nil {
			inputs = append(inputs, text)
		}
	}
	return inputs
}

func zzCheck() error {
	doc, err := ParseForWrite(zzQuoted, nil)
	if err != nil {
		rendered := "?"
		if parsed, perr := Parse(zzQuoted); perr == nil {
			if text, rerr := Render(parsed); rerr == nil {
				rendered = strconv.Quote(text)
			}
		}
		return fmt.Errorf("%v; Render(Parse) now writes %s", err, rendered)
	}
	if codes := readCodeAndSpread(doc).codes; len(codes) != 1 || codes[0] != "  x" {
		return fmt.Errorf("codes %q", codes)
	}
	return nil
}

func TestZZReadBackStress(t *testing.T) {
	inputs := zzInputs(t)
	t.Logf("PROBE %d inputs", len(inputs))
	ops := []struct {
		name string
		run  func(string)
	}{
		{"Parse", func(s string) { _, _ = Parse(s) }},
		{"ParseRendering", func(s string) { _, _ = ParseRendering(s) }},
		{"ParseForWrite", func(s string) { _, _ = ParseForWrite(s, nil) }},
		{"ParseFragment-open", func(s string) { _, _ = ParseFragment(s, true, NewWriteBudget()) }},
		{"ParseFragment-inner", func(s string) { _, _ = ParseFragment(s, false, NewWriteBudget()) }},
		{"Render", func(s string) {
			if doc, err := Parse(s); err == nil {
				_, _ = Render(doc)
			}
		}},
	}
	serial := func(label string, rounds int, seed uint64) {
		random := rand.New(rand.NewPCG(seed, 0))
		failed := 0
		for round := range rounds {
			op, input := random.IntN(len(ops)), random.IntN(len(inputs))
			ops[op].run(inputs[input])
			if err := zzCheck(); err != nil {
				failed++
				if failed <= 10 {
					t.Logf("PROBE %s fail at round %d after %s of input %d (%.80q): %v", label, round, ops[op].name, input, inputs[input], err)
				}
			}
		}
		t.Logf("PROBE %s: %d of %d checks failed", label, failed, rounds)
	}
	serial("fresh", 1, 1)
	serial("serial", 3000, 1)
	var mu sync.Mutex
	failed, checks := 0, 0
	var group sync.WaitGroup
	for worker := range 16 {
		group.Add(1)
		go func() {
			defer group.Done()
			random := rand.New(rand.NewPCG(uint64(worker+2), 0))
			for range 400 {
				if worker%2 == 0 {
					ops[random.IntN(len(ops))].run(inputs[random.IntN(len(inputs))])
					continue
				}
				err := zzCheck()
				mu.Lock()
				checks++
				if err != nil {
					failed++
					if failed <= 10 {
						t.Logf("PROBE concurrent fail: %v", err)
					}
				}
				mu.Unlock()
			}
		}()
	}
	group.Wait()
	t.Logf("PROBE concurrent: %d of %d checks failed", failed, checks)
}
