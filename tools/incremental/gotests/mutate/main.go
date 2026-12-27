// Command mutate looks for a test that the engine would keep wrongly. It changes one declaration at a
// time, of those that some test can reach and did not use, runs the tests that the engine would keep,
// and names each that fails.
//
//	mutate -tree <checkout> -package <pattern> -marks <dir> -seed <n> -n <changes> [-part <i>/<k>] -out <file>
//
// The seed alone chooses the changes. A change counts only where the engine keeps a test that testkeys
// would run, because the engine's finer answers show nowhere else. The tests that the engine would run are
// run as well, apart from the others, so that the count of changes that broke one of them says whether the
// changes bite. With -bites only a change that breaks one of those counts, and no function that panics is
// among them: such a function shows that the marks are right, and the other kinds show that the answers
// about types, constants and variables are. Each test has a process of its own, as in the marks,
// or with -together they share one.
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/incremental/gotests/uses"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// report is one change and what came of it.
type report struct {
	Change   string   `json:"change"`
	Decl     string   `json:"decl"`
	Skipped  string   `json:"skipped,omitempty"`
	Kept     int      `json:"kept"`
	Finer    int      `json:"kept_and_testkeys_runs"`
	Runs     int      `json:"runs"`
	Bites    bool     `json:"bites"`
	Broke    string   `json:"broke,omitempty"`
	Wrong    []string `json:"wrong_keeps,omitempty"`
	Flaky    []string `json:"flaky,omitempty"`
	KeptRan  int      `json:"kept_passed"`
	Seconds  float64  `json:"seconds"`
	KeptList []string `json:"-"`
}

type bench struct {
	tree, pkg, dir, work string
	was                  *analysis.Binary
	processes            []marks.Process
	together, bites      bool
	limit                time.Duration
	base                 string
	options              analysis.Options
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
}

func run() error {
	b := &bench{}
	var dir, out, part string
	var seed uint64
	var n int
	flag.StringVar(&b.tree, "tree", ".", "the checkout, which the program changes and puts back")
	flag.StringVar(&b.pkg, "package", "", "the package under test")
	flag.StringVar(&dir, "marks", "", "the marks of a run of the unchanged tree in one process")
	flag.StringVar(&b.options.Store, "store", "", "where the analysis of each package is kept")
	flag.Uint64Var(&seed, "seed", 1, "what chooses the changes")
	flag.IntVar(&n, "n", 100, "how many changes to make")
	flag.StringVar(&part, "part", "0/1", "which of the changes this program makes, as <i>/<k>")
	flag.BoolVar(&b.together, "together", false, "the marks are of a run with one process for all tests")
	flag.BoolVar(&b.bites, "bites", false, "count only changes that break a test, and none that makes a function panic")
	flag.DurationVar(&b.limit, "timeout", 2*time.Minute, "how long one process of tests may take; a change can make a test wait for ever")
	flag.StringVar(&out, "out", "", "the file that gets one line of JSON for each change")
	flag.Parse()
	var mine, parts int
	if _, err := fmt.Sscanf(part, "%d/%d", &mine, &parts); err != nil {
		return fmt.Errorf("-part %q is not <i>/<k>", part)
	}
	ctx := context.Background()
	var err error
	if b.tree, err = filepath.Abs(b.tree); err != nil {
		return err
	}
	if b.was, err = analysis.Load(ctx, b.tree, b.pkg, b.options); err != nil {
		return err
	}
	if b.was.Unknown != "" {
		return fmt.Errorf("nothing can be kept: %s", b.was.Unknown)
	}
	if b.processes, err = marks.ReadDir(dir); err != nil {
		return err
	}
	if b.together && len(b.processes) != 1 {
		return fmt.Errorf("%s holds %d processes, and with -together this program compares one", dir, len(b.processes))
	}
	if verdicts, whole := b.verdicts(b.was); whole != "" || slices.ContainsFunc(verdicts, func(v uses.Verdict) bool { return v.Runs }) {
		return errors.New("the marks are not of this tree: a test would run with no change")
	} else if len(verdicts) == 0 {
		return errors.New("the marks name no test")
	}
	for _, p := range b.was.Packages {
		if p.Path == b.was.Path {
			b.dir = p.Dir
		}
	}
	if b.work, err = os.MkdirTemp("", "mutate-"); err != nil {
		return err
	}
	defer os.RemoveAll(b.work)
	b.base = filepath.Join(b.work, "base.test")
	if text, err := b.compile(ctx, b.base); err != nil {
		return fmt.Errorf("the unchanged test binary does not build: %w\n%s", err, text)
	}
	log, err := os.Create(out)
	if err != nil {
		return err
	}
	defer log.Close()
	all, err := changes(b.was, b.processes)
	if err != nil {
		return err
	}
	if b.bites {
		delete(all, panics)
	}
	for kind, list := range all {
		fmt.Printf("%d places for %s\n", len(list), kind)
		// Each part has places of its own, so no change is made twice.
		var own []change
		for i, c := range list {
			if i%parts == mine {
				own = append(own, c)
			}
		}
		all[kind] = own
	}
	random := rand.New(rand.NewPCG(seed, uint64(mine)))
	kinds := make([]string, 0, len(all))
	for kind := range all {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	made := 0
	for at := 0; made < n/parts && len(kinds) > 0; at++ {
		kind := kinds[at%len(kinds)]
		list := all[kind]
		if len(list) == 0 {
			kinds = slices.DeleteFunc(kinds, func(k string) bool { return k == kind })
			continue
		}
		i := random.IntN(len(list))
		c := list[i]
		all[kind] = slices.Delete(list, i, i+1)
		r, err := b.try(ctx, c)
		if err != nil {
			return err
		}
		if r.Skipped == "" {
			made++
		}
		data, err := json.Marshal(r)
		if err != nil {
			return err
		}
		fmt.Fprintln(log, string(data))
		fmt.Println(string(data))
	}
	return nil
}

// verdicts says what the engine would do with each top-level test once the tree is as now says.
func (b *bench) verdicts(now *analysis.Binary) (all []uses.Verdict, whole string) {
	for _, p := range b.processes {
		some, why := uses.Verdicts(p, b.was, now)
		whole = why
		for _, v := range some {
			if !strings.Contains(v.Name, "/") {
				all = append(all, v)
			}
		}
	}
	return all, whole
}

func (b *bench) compile(ctx context.Context, to string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "test", "-c", "-vet=off", "-o", to, b.pkg)
	cmd.Dir = b.tree
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (b *bench) try(ctx context.Context, c change) (r report, err error) {
	began := time.Now()
	r = report{Change: c.kind, Decl: c.decl}
	defer func() { r.Seconds = time.Since(began).Seconds() }()
	before, err := os.ReadFile(c.file)
	if err != nil {
		return r, err
	}
	defer func() { err = errors.Join(err, os.WriteFile(c.file, before, 0o644)) }()
	after, ok := c.apply(before)
	if !ok {
		r.Skipped = "the change does not apply"
		return r, nil
	}
	if err := os.WriteFile(c.file, after, 0o644); err != nil {
		return r, err
	}
	now, err := analysis.Load(ctx, b.tree, b.pkg, b.options)
	if err != nil {
		r.Skipped = "it cannot be analysed: " + err.Error()
		return r, nil
	}
	verdicts, whole := b.verdicts(now)
	if whole != "" {
		r.Skipped = "every test runs: " + whole
		return r, nil
	}
	var kept, stale []string
	for _, v := range verdicts {
		switch {
		case v.Runs:
			stale = append(stale, v.Name)
		default:
			kept = append(kept, v.Name)
			if v.Static {
				r.Finer++
			}
		}
	}
	r.Kept, r.Runs = len(kept), len(stale)
	if r.Finer == 0 {
		r.Skipped = fmt.Sprintf("it tells nothing: no test is kept against testkeys, and %d run", len(stale))
		return r, nil
	}
	binary := filepath.Join(b.work, "changed.test")
	if text, err := b.compile(ctx, binary); err != nil {
		r.Skipped = "it does not compile: " + strings.TrimSpace(text)[:min(160, len(strings.TrimSpace(text)))]
		return r, nil
	}
	if len(stale) > 0 {
		passed, last := b.tests(ctx, binary, stale)
		if r.Bites = len(passed) < len(stale); r.Bites {
			r.Broke = fmt.Sprintf("%d of %d do not pass; %s", len(stale)-len(passed), len(stale), last)
		}
	}
	if b.bites && !r.Bites {
		r.Skipped = "it breaks no test"
		return r, nil
	}
	passed, _ := b.tests(ctx, binary, kept)
	r.KeptRan = len(passed)
	for _, name := range kept {
		if slices.Contains(passed, name) {
			continue
		}
		// One failure can be chance. A keep is wrong where the test fails alone three times with the change
		// and passes alone three times without it.
		failures, passes := 0, 0
		for range 3 {
			if again, _ := b.tests(ctx, binary, []string{name}); len(again) == 0 {
				failures++
			}
			if again, _ := b.tests(ctx, b.base, []string{name}); len(again) == 1 {
				passes++
			}
		}
		if failures == 3 && passes == 3 {
			r.Wrong = append(r.Wrong, name)
		} else {
			r.Flaky = append(r.Flaky, fmt.Sprintf("%s: alone it fails %d of 3 with the change and passes %d of 3 without", name, failures, passes))
		}
	}
	return r, nil
}

var ended = regexp.MustCompile(`(?m)^\x16--- (PASS|FAIL|SKIP): (\S+)`)

// tests runs these tests, and gives those that passed or skipped themselves, and the first line that says
// what went wrong.
func (b *bench) tests(ctx context.Context, binary string, names []string) (passed []string, wrong string) {
	if b.together {
		return b.inOne(ctx, binary, names)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, name := range names {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			one, why := b.inOne(ctx, binary, []string{name})
			mu.Lock()
			defer mu.Unlock()
			passed, wrong = append(passed, one...), cmp.Or(wrong, why)
		})
	}
	wg.Wait()
	return passed, wrong
}

func (b *bench) inOne(ctx context.Context, binary string, names []string) (passed []string, wrong string) {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.v=test2json", "-test.count=1", "-test.timeout="+b.limit.String(), "-test.run=^("+strings.Join(quoted, "|")+")$")
	cmd.Dir = b.dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	_ = cmd.Run()
	for _, m := range ended.FindAllStringSubmatch(out.String(), -1) {
		if m[1] != "FAIL" && !strings.Contains(m[2], "/") {
			passed = append(passed, m[2])
		}
	}
	if len(passed) == len(names) {
		return passed, ""
	}
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") || strings.Contains(line, "\x16--- FAIL") {
			wrong = strings.TrimSpace(strings.Trim(line, "\x16"))
			break
		}
	}
	return passed, wrong[:min(200, len(wrong))]
}
