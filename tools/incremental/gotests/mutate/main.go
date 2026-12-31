// Command mutate looks for a test that the engine keeps wrongly. It lets the engine watch the tests of a package until all
// that can be kept are kept. Then it changes one declaration at a time, of those that some test can reach and did not use,
// asks the engine which tests hold now, runs those from nothing, and names each that fails.
//
//	mutate -bin <dir> -tree <checkout> -package <pattern> -seed <n> -n <changes> [-part <i>/<k>] -out <file>
//
// The directory holds the programs incremental-engine, gotests and rewrite. The seed alone chooses the changes. A change
// counts only where the engine keeps a test that testkeys would run, because the engine's finer answers show nowhere else.
// The tests that the engine would run are run as well, so that the count of changes that broke one of them says whether
// the changes bite. With -bites only a change that breaks one of those counts, and no function that panics is
// among them: such a function shows that the marks are right, and the other kinds show that the answers
// about types, constants and variables are.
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

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// report is one change and what came of it.
type report struct {
	Change  string  `json:"change"`
	Decl    string  `json:"decl"`
	Skipped string  `json:"skipped,omitempty"`
	Kept    int     `json:"kept"`
	Finer   int     `json:"kept_and_testkeys_runs"`
	Runs    int     `json:"runs"`
	Bites   bool    `json:"bites"`
	Broke   string  `json:"broke,omitempty"`
	Wrong   []wrong `json:"wrong_keeps,omitempty"`
	Flaky   []wrong `json:"flaky,omitempty"`
	KeptRan int     `json:"kept_passed"`
	Seconds float64 `json:"seconds"`
}

// wrong is a kept test that failed after the change. Fails and Before are how many of Of runs of the test alone fail with
// the change and without it. A test need not take the changed path in each run, so one failure more than before counts.
//
// Named says that the test can reach the changed declaration by mention from what it used. Then a keep names that
// declaration as one that the recorded run did not run, and the keep is not silent.
type wrong struct {
	Test   string `json:"test"`
	Named  bool   `json:"named"`
	Fails  int    `json:"fails"`
	Before int    `json:"before"`
	Of     int    `json:"of"`
}

type bench struct {
	bin, tree, pkg, dir, work string
	was                       *analysis.Binary
	bites                     bool
	limit                     time.Duration
	base                      string
	options                   analysis.Options
	// kept are the tests that the engine keeps with no change, and ran the tests of which each declaration is in the record.
	kept []string
	ran  map[string]map[string]bool
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
}

func run() error {
	b := &bench{}
	var out, part string
	var seed uint64
	var n int
	flag.StringVar(&b.bin, "bin", "", "the directory with the programs incremental-engine, gotests and rewrite")
	flag.StringVar(&b.tree, "tree", ".", "the checkout, which the program changes and puts back")
	flag.StringVar(&b.pkg, "package", "", "the package under test")
	flag.Uint64Var(&seed, "seed", 1, "what chooses the changes")
	flag.IntVar(&n, "n", 100, "how many changes to make")
	flag.StringVar(&part, "part", "0/1", "which of the changes this program makes, as <i>/<k>")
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
	if b.work, err = os.MkdirTemp("", "mutate-"); err != nil {
		return err
	}
	defer os.RemoveAll(b.work)
	b.options.Store = filepath.Join(b.work, "keep")
	if b.was, err = analysis.Load(ctx, b.tree, b.pkg, b.options); err != nil {
		return err
	}
	if b.was.Unknown != "" {
		return fmt.Errorf("nothing can be kept: %s", b.was.Unknown)
	}
	if b.ran, err = b.settle(ctx); err != nil {
		return err
	}
	for _, p := range b.was.Packages {
		if p.Path == b.was.Path {
			b.dir = p.Dir
		}
	}
	b.base = filepath.Join(b.work, "base.test")
	if text, err := b.compile(ctx, b.base); err != nil {
		return fmt.Errorf("the unchanged test binary does not build: %w\n%s", err, text)
	}
	log, err := os.Create(out)
	if err != nil {
		return err
	}
	defer log.Close()
	all, err := changes(b.was, b.ran)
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

// given are the variables that the engine gives the plug-in: what the go command needs.
var given = []string{"HOME", "GOCACHE", "GOENV", "GOFLAGS", "GOMODCACHE", "GOPATH", "GOPROXY", "GOROOT", "GOSUMDB", "GOTOOLCHAIN", "GOWORK"}

// engine runs a command of the engine's program over the tree, and gives each line of what it says.
func (b *bench) engine(ctx context.Context, command string, more ...string) ([]string, error) {
	args := []string{command, "--store", filepath.Join(b.work, "store"), "--root", b.tree}
	if command == "run" {
		args = append(args, "--watch")
	}
	if command != "show" {
		// The list of given variables is in each record, so status holds nothing without the same list.
		for _, name := range given {
			args = append(args, "--give", name)
		}
		args = append(args, "--accept", "plug-in", "--", filepath.Join(b.bin, "gotests"), "-rewrite", filepath.Join(b.bin, "rewrite"), "-keep", b.options.Store, b.pkg)
	} else {
		args = []string{command, "--store", filepath.Join(b.work, "store")}
	}
	cmd := exec.CommandContext(ctx, filepath.Join(b.bin, "incremental-engine"), append(args, more...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var failed *exec.ExitError
	if errors.As(err, &failed) && failed.ExitCode() == 1 {
		// A test has no result, or it failed. Its line says so.
		err = nil
	}
	if err != nil {
		text := stderr.String()
		return nil, fmt.Errorf("incremental-engine %s: %w\n%s", command, err, text[max(0, len(text)-2000):])
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n"), nil
}

// said splits such a line as "kept      example.com/project TestArea: seen by the engine" into its first word and the test.
func said(line string) (word, test string) {
	words := strings.Fields(line)
	if len(words) < 3 {
		return "", ""
	}
	return words[0], strings.TrimSuffix(words[2], ":")
}

// settle lets the engine watch the unchanged tests until a run keeps as many as the one before. It gives the tests of
// which each declaration is in the record.
func (b *bench) settle(ctx context.Context) (map[string]map[string]bool, error) {
	before := -1
	for range 5 {
		lines, err := b.engine(ctx, "run")
		if err != nil {
			return nil, err
		}
		b.kept = nil
		count := map[string]int{}
		for _, line := range lines {
			word, test := said(line)
			count[word]++
			if word == "kept" {
				b.kept = append(b.kept, test)
			} else if before >= 0 {
				fmt.Println("not kept:", line)
			}
		}
		fmt.Println("recorded:", count)
		if len(b.kept) == before && before > 0 {
			break
		}
		before = len(b.kept)
	}
	if len(b.kept) == 0 {
		return nil, errors.New("the engine keeps no test of the unchanged tree, so nothing can be compared")
	}
	ran := map[string]map[string]bool{}
	for _, test := range b.kept {
		lines, err := b.engine(ctx, "show", b.was.Name+" "+test)
		if err != nil {
			return nil, err
		}
		found := false
		for _, m := range code.FindAllStringSubmatch(lines[0], -1) {
			if ran[m[1]] == nil {
				ran[m[1]] = map[string]bool{}
			}
			ran[m[1]][test], found = true, true
		}
		if !found {
			return nil, fmt.Errorf("the record of %s names no declaration: %.300s", test, lines[0])
		}
	}
	return ran, nil
}

// code finds the question for a declaration in a record.
var code = regexp.MustCompile(`"own":\["code","([^"]+)"\]`)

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
	lines, err := b.engine(ctx, "status")
	if err != nil {
		r.Skipped = "the engine cannot say what holds: " + err.Error()
		return r, nil
	}
	var kept, stale []string
	for _, line := range lines {
		word, test := said(line)
		switch {
		case !slices.Contains(b.kept, test):
		case word != "holds":
			stale = append(stale, test)
		default:
			kept = append(kept, test)
			if b.was.Keys[test] == "" || b.was.Keys[test] != now.Keys[test] {
				r.Finer++
			}
		}
	}
	if len(kept)+len(stale) != len(b.kept) {
		return r, fmt.Errorf("the engine kept %d tests, and now it says something of %d of them", len(b.kept), len(kept)+len(stale))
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
		one := b.compare(ctx, binary, name)
		one.Named = b.reaches(name, c.decl)
		if one.Before == 0 && one.Fails > 0 {
			r.Wrong = append(r.Wrong, one)
		} else {
			r.Flaky = append(r.Flaky, one)
		}
	}
	return r, nil
}

// compare runs a test alone with the change and without it, in turn. Three failures against three passes are enough. Else
// it goes on, because a test that takes the changed path in one run of three can well pass three times.
func (b *bench) compare(ctx context.Context, binary, name string) wrong {
	const few, many = 3, 40
	one := wrong{Test: name}
	for one.Of < many {
		if again, _ := b.inOne(ctx, binary, []string{name}); len(again) == 0 {
			one.Fails++
		}
		if again, _ := b.inOne(ctx, b.base, []string{name}); len(again) == 0 {
			one.Before++
		}
		if one.Of++; one.Of == few && one.Fails == few && one.Before == 0 {
			break
		}
	}
	return one
}

// reaches says whether a test reaches a declaration by mention from what its record holds.
func (b *bench) reaches(test, decl string) bool {
	var from []int32
	to := int32(-1)
	for i, u := range b.was.Uses {
		if b.ran[u.ID][test] || u.Runs || u.ID == b.was.Path+"."+test || u.ID == b.was.Path+"_test."+test {
			from = append(from, int32(i))
		}
		if u.ID == decl {
			to = int32(i)
		}
	}
	return slices.Contains(analysis.Closure(b.was.Uses, from...), to)
}

var ended = regexp.MustCompile(`(?m)^\x16--- (PASS|FAIL|SKIP): (\S+)`)

// tests runs these tests, and gives those that passed or skipped themselves, and the first line that says
// what went wrong.
func (b *bench) tests(ctx context.Context, binary string, names []string) (passed []string, wrong string) {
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
