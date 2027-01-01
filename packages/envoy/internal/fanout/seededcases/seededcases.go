// Package seededcases runs a test over many numbered cases, each decided by its number alone.
package seededcases

import (
	"flag"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
)

const atOnce = 16

var (
	first = flag.Uint64("cases-first", 1, "the first case of a test over numbered cases")
	count = flag.Uint64("cases", 600, "how many cases a test over numbered cases runs")
	trace = flag.Bool("cases-trace", false, "print the steps of every case")
)

// Played is what one case did: its steps, and its fault where it has one.
type Played struct {
	Steps []string
	Fault string
}

type failure struct {
	cases, number uint64
	steps         []string
}

// Run plays the cases from -cases-first on, several at once. It fails the test once for each kind of fault,
// with the number and the steps of the shortest case that has it. The flags -cases-first=N -cases=1 play
// case N again.
func Run(t *testing.T, play func(number uint64) Played) {
	t.Helper()
	failures, numbers := map[string]*failure{}, make(chan uint64)
	var mu sync.Mutex
	var players sync.WaitGroup
	for range atOnce {
		players.Go(func() {
			for number := range numbers {
				got := play(number)
				mu.Lock()
				if *trace {
					t.Logf("case %d:\n%s", number, strings.Join(got.Steps, "\n"))
				}
				if got.Fault != "" {
					f := failures[got.Fault]
					if f == nil {
						f = &failure{number: number, steps: got.Steps}
						failures[got.Fault] = f
					}
					f.cases++
					if len(got.Steps) < len(f.steps) || len(got.Steps) == len(f.steps) && number < f.number {
						f.number, f.steps = number, got.Steps
					}
				}
				mu.Unlock()
			}
		})
	}
	for number := range *count {
		numbers <- *first + number
	}
	close(numbers)
	players.Wait()
	for _, fault := range slices.Sorted(maps.Keys(failures)) {
		f := failures[fault]
		t.Errorf("%s: %d of %d cases, the shortest is case %d:\n%s", fault, f.cases, *count, f.number, strings.Join(f.steps, "\n"))
	}
}
