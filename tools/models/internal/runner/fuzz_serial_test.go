package runner

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// The fuzz binaries run one at a time, and each takes a worker for every CPU the process may use
// (CPUs), with GOMAXPROCS at the same count; the entry's subtest limit, which differs from it here,
// never becomes a fuzz worker limit. CPUs differs from Go's own count here too (distinctCPUs).
func TestFuzzConcurrencyMatchesReference(t *testing.T) {
	s, m, _ := fixture(t)
	s.options.Jobs = 2
	workers := distinctCPUs(t)
	subtests := CPUs + 16
	m.GoTests = []manifest.GoTest{
		{Name: "first", Module: "mod", Package: "checks", Run: "^TestFirst$", Fuzz: "FuzzFirst", Parallel: subtests},
		{Name: "second", Module: "mod", Package: "other", Run: "^TestSecond$", Fuzz: "FuzzSecond", Parallel: subtests},
	}
	m.Properties = []manifest.Property{{Name: "firstAgrees", GoTest: "first"}, {Name: "secondAgrees", GoTest: "second"}}
	cache := t.TempDir()
	var mu sync.Mutex
	active, maximum := 0, 0
	// Under synctest a serial run waits out the whole window on the fake
	// clock, so no load of the machine makes two runs look serial. The channel
	// belongs to the bubble, which idles only on what it owns.
	synctest.Test(t, func(t *testing.T) {
		both := make(chan struct{})
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if work := c.Env["GOWORK"]; work != filepath.Join(filepath.Dir(c.Dir), "go.work") || !manifest.RegularFile(work) {
				t.Errorf("fuzz tree workspace %q is not the tree's own go.work", work)
			}
			switch c.Args[1] {
			case "list":
				return checker.Output{Text: goPackage + "\n"}
			case "env":
				return checker.Output{Text: cache + "\n"}
			case "test":
				mu.Lock()
				active++
				if active > maximum {
					maximum = active
				}
				if active == 2 {
					close(both)
				}
				mu.Unlock()
				select {
				case <-both:
				case <-time.After(250 * time.Millisecond):
				case <-ctx.Done():
				}
				if i := slices.Index(c.Args, "-parallel"); i < 0 || i+1 == len(c.Args) || c.Args[i+1] != workers {
					t.Errorf("fuzz run's workers are not the %s CPUs the process may use: %v", workers, c.Args)
				}
				if slices.Contains(c.Args, strconv.Itoa(subtests)) {
					t.Errorf("fuzz run inherited the entry's subtest limit %d: %v", subtests, c.Args)
				}
				if c.Env["GOMAXPROCS"] != workers {
					t.Errorf("fuzz run's GOMAXPROCS = %q, want %s", c.Env["GOMAXPROCS"], workers)
				}
				i := slices.Index(c.Args, "-run")
				name := strings.Trim(c.Args[i+1], "^$")
				mu.Lock()
				active--
				mu.Unlock()
				return checker.Output{Text: goEvents(name, "pass")}
			}
			return checker.Output{Problem: "unexpected command"}
		}
		if err := s.goTests(t.Context(), m, "", "", manifest.Depth{Fuzz: "1s"}, true, make(faultTasks)); err != nil {
			t.Fatal(err)
		}
	})
	if len(s.results.Rows) != 2 {
		t.Fatalf("ran no fuzz stage: %+v", s.results.Rows)
	}
	if maximum != 1 {
		t.Fatalf("%d fuzz binaries overlapped; cache %s", maximum, filepath.Base(cache))
	}
}
