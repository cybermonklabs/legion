// Command run plays the lease part on many processors: its tests, every build with a broken rule, the
// part against itself with one line put back, and random orders. It is run from the folder above.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

type brokenBuild struct {
	ID, Case, File, Old, New string
}

const (
	quick     = "^TestLease"
	notQuick  = "RandomOrders|EveryOrder|UnderTheWatch"
	firstPlay = 30000
	shares    = 4
)

// With TRY set, everything is played in small, to see that the folder runs.
var (
	isTry       = os.Getenv("TRY") != ""
	randomPlays = 20000
	plays       = 1000
	searchParts = 60
)

var failed = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

func main() {
	if isTry {
		randomPlays, plays, searchParts = 200, 200, 1
	}
	var wrong int
	for _, step := range []struct {
		name string
		does func() error
	}{
		{"tests", playsTests},
		{"builds", playsBuilds},
		{"the second line", func() error { return compares("second-line") }},
		{"the search", searches},
	} {
		began := time.Now()
		fmt.Printf("\n=== %s\n", step.name)
		if err := step.does(); err != nil {
			fmt.Printf("%s: %v\n", step.name, err)
			wrong++
		}
		fmt.Printf("=== %s took %s\n", step.name, time.Since(began).Round(time.Second))
	}
	fmt.Printf("\n%d steps could not be played\n", wrong)
}

func builds(dir, binary string) (string, error) {
	out, err := exec.Command("go", "test", "-c", "-vet=off", "-o", binary, "./"+dir).CombinedOutput()
	return string(out), err
}

func runs(limit time.Duration, env []string, binary string, args ...string) (out string, isLate bool) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = append(os.Environ(), env...)
	text, _ := cmd.CombinedOutput()
	return string(text), ctx.Err() != nil
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

func fails(out string) []string {
	var names []string
	for _, m := range failed.FindAllStringSubmatch(out, -1) {
		names = append(names, m[1])
	}
	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return !strings.Contains(name, "/") && slices.ContainsFunc(names, func(other string) bool { return strings.HasPrefix(other, name+"/") })
	})
	if len(names) == 0 && strings.Contains(out, "panic:") {
		names = []string{"panic"}
	}
	return names
}

func inParallel(n int, does func(i int)) {
	var all sync.WaitGroup
	free := make(chan struct{}, runtime.GOMAXPROCS(0))
	for i := range n {
		all.Add(1)
		free <- struct{}{}
		go func() {
			defer func() { <-free; all.Done() }()
			does(i)
		}()
	}
	all.Wait()
}

func playsTests() error {
	binary, err := filepath.Abs("tests.bin")
	if err != nil {
		return err
	}
	if out, err := builds("part", binary); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	out, isLate := runs(5*time.Minute, nil, binary, "-test.v", "-test.run", quick, "-test.skip", notQuick)
	fmt.Printf("%d tests and %d runs pass, %d fail, stopped by the limit: %t; last line: %s\n",
		len(regexp.MustCompile(`(?m)^--- PASS`).FindAllString(out, -1)), len(regexp.MustCompile(`(?m)^    --- PASS`).FindAllString(out, -1)), len(fails(out)), isLate, lastLine(out))
	return nil
}

func playsBuilds() error {
	raw, err := os.ReadFile("builds.json")
	if err != nil {
		return err
	}
	var all []brokenBuild
	if err := json.Unmarshal(raw, &all); err != nil {
		return err
	}
	if isTry {
		all = all[len(all)-3:]
	}
	verdicts, counts := make([]string, len(all)), map[string]int{}
	inParallel(len(all), func(i int) { verdicts[i] = playsBuild(i, all[i]) })
	for i, verdict := range verdicts {
		word, _, _ := strings.Cut(verdict, ":")
		counts[word]++
		fmt.Printf("BUILD %s %s\n", all[i].ID, verdict)
	}
	fmt.Printf("%d builds: %d seen by the test that is named, %d seen by another, %d not seen, %d not compiled, %d not fitting\n",
		len(all), counts["SEEN"], counts["SEEN ELSEWHERE"], counts["NOT SEEN"], counts["NOT COMPILED"], counts["NOT FITTING"])
	return nil
}

func playsBuild(i int, b brokenBuild) string {
	dir := fmt.Sprintf("broken%d", i)
	defer os.RemoveAll(dir)
	files, err := filepath.Glob("part/*.go")
	if err != nil || os.Mkdir(dir, 0o755) != nil {
		return "NOT FITTING: the folder"
	}
	for _, file := range files {
		name := filepath.Base(file)
		if name == "lease_search_test.go" || name == "lease_watch_test.go" {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return "NOT FITTING: " + err.Error()
		}
		text := string(raw)
		if name == b.File {
			if strings.Count(text, b.Old) != 1 {
				return "NOT FITTING: the old text stands there " + fmt.Sprint(strings.Count(text, b.Old)) + " times"
			}
			text = strings.Replace(text, b.Old, b.New, 1)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			return "NOT FITTING: " + err.Error()
		}
	}
	binary, err := filepath.Abs(dir + "/broken.bin")
	if err != nil {
		return "NOT FITTING: " + err.Error()
	}
	if out, err := builds(dir, binary); err != nil {
		return "NOT COMPILED: " + strings.ReplaceAll(out, "\n", " ")
	}
	out, isLate := runs(2*time.Minute, nil, binary, "-test.v", "-test.run", quick)
	names := fails(out)
	switch {
	case isLate:
		return "SEEN: its tests go on for ever"
	case len(names) == 0:
		return "NOT SEEN: named " + b.Case
	case slices.ContainsFunc(names, func(name string) bool {
		return strings.HasPrefix(name[strings.LastIndex(name, "/")+1:], b.Case) || strings.HasPrefix(name, b.Case)
	}):
		return fmt.Sprintf("SEEN: %d fail", len(names))
	}
	return fmt.Sprintf("SEEN ELSEWHERE: named %s, %d fail: %s", b.Case, len(names), strings.Join(names[:min(3, len(names))], ", "))
}

func compares(dir string) error {
	binary, err := filepath.Abs(dir + ".bin")
	if err != nil {
		return err
	}
	if out, err := builds(dir, binary); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	n := randomPlays / plays
	var mu sync.Mutex
	kinds, first := map[string]int{}, map[string][]string{}
	var orders, differ, late int
	inParallel(n, func(i int) {
		env := []string{fmt.Sprintf("PLAYS=%d", plays), fmt.Sprintf("FIRST=%d", firstPlay+i*plays/shares)}
		out, isLate := runs(20*time.Minute, env, binary, "-test.run", "^TestLeaseRandomOrders", "-test.timeout", "20m")
		mu.Lock()
		defer mu.Unlock()
		if isLate {
			late++
		}
		lines := bufio.NewScanner(strings.NewReader(out))
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var a, b int
			switch line := lines.Text(); {
			case strings.HasPrefix(line, "DIFF "):
				kind, seed, _ := strings.Cut(strings.TrimPrefix(line, "DIFF "), " | seed ")
				first[kind] = append(first[kind], seed)
			case strings.HasPrefix(line, "KIND "):
				number, kind, _ := strings.Cut(strings.TrimPrefix(line, "KIND "), " ")
				fmt.Sscan(number, &a)
				kinds[kind] += a
			default:
				if m, _ := fmt.Sscanf(line, "%d orders, %d differ", &a, &b); m == 2 {
					orders, differ = orders+a, differ+b
				}
			}
		}
	})
	fmt.Printf("%d orders, %d differ, in %d kinds; %d shares of %d stopped by the limit\n", orders, differ, len(kinds), late, n)
	for _, kind := range slices.SortedFunc(mapsKeys(kinds), func(a, b string) int { return kinds[b] - kinds[a] }) {
		fmt.Printf("KIND %d | %s | seeds %s\n", kinds[kind], kind, strings.Join(first[kind][:min(3, len(first[kind]))], "; "))
	}
	return nil
}

func mapsKeys(m map[string]int) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func searches() error {
	binary, err := filepath.Abs("tests.bin")
	if err != nil {
		return err
	}
	n := searchParts
	outs := make([]string, n)
	var late int
	var mu sync.Mutex
	inParallel(n, func(i int) {
		env := []string{fmt.Sprintf("PLAYS=%d", plays), fmt.Sprintf("FIRST=%d", 100000+i*plays/shares)}
		out, isLate := runs(20*time.Minute, env, binary, "-test.v", "-test.run", "^TestLeaseRandomOrders", "-test.timeout", "20m")
		mu.Lock()
		defer mu.Unlock()
		if outs[i] = out; isLate {
			late++
		}
	})
	kind := regexp.MustCompile(`_test\.go:\d+: ([^\n]*), in (\d+) of \d+ orders, such as:\n(?s:(.*?))\n\s*END`)
	counts, shortest := map[string]int{}, map[string]string{}
	var bad int
	for _, out := range outs {
		if lastLine(out) != "PASS" {
			bad++
		}
		for _, m := range kind.FindAllStringSubmatch(out, -1) {
			var many int
			fmt.Sscan(m[2], &many)
			counts[m[1]] += many
			if old, isKnown := shortest[m[1]]; !isKnown || len(m[3]) < len(old) {
				shortest[m[1]] = m[3]
			}
		}
	}
	fmt.Printf("%d orders in %d shares; the last line is not PASS in %d shares, %d stopped by the limit, %d kinds\n", n*plays, n, bad, late, len(counts))
	for _, k := range slices.SortedFunc(mapsKeys(counts), func(a, b string) int { return counts[b] - counts[a] }) {
		fmt.Printf("FOUND %d | %s\n%s\nEND\n", counts[k], k, shortest[k])
	}
	return nil
}
