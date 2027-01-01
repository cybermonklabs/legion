// Command plant looks for a small process of tests that the rule of package groups would leave out wrongly.
//
//	plant -trees <checkout>[,<checkout>...] -package <pattern> -seed <n> -n <changes> -work <dir> -out <file>
//
// It builds the package's tests with flags, runs groups of neighbouring tests, one process for each, and records what each ran. Then
// it makes one change at a time, asks the rule which processes hold, builds the changed program, runs the kept ones all the same, and
// names each that fails. A change breaks nothing that a test can see more often than one would think, so some of the processes that
// the rule would run again are run as well: only a change that breaks one of those, or a kept one, has tested anything.
//
// A search that finds nothing has shown nothing unless it can find something. So for every change three rules are asked that are blind
// on purpose, each in one way, and the same runs say how often they are wrong.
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
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// The rules that are asked about every change. All but the first are blind on purpose.
const (
	today     = "what the compiler made of what ran, and of all that starts"
	noRan     = "blind to what ran"
	noMention = "blind to types, constants and variables"
	noNew     = "blind to what runs before the first test"
	noStart   = "blind to init functions and first values too"
)

var rules = []string{today, noRan, noMention, noNew, noStart}

// report is one change and what came of it. Kept and Wrong are by rule. Groups is how many processes were recorded, Depend in how
// many of them something ran that depends on the changed declaration, KeptRan how many processes that the rule keeps were run with the
// change, and Others how many of the rest.
type report struct {
	Change   string              `json:"change"`
	Decl     string              `json:"decl"`
	Skipped  string              `json:"skipped,omitempty"`
	Groups   int                 `json:"groups"`
	Depend   int                 `json:"depend"`
	Kept     map[string]int      `json:"kept,omitempty"`
	KeptRan  int                 `json:"kept_ran"`
	KeptTest int                 `json:"kept_tests"`
	Others   int                 `json:"others_ran"`
	Broke    int                 `json:"others_broke"`
	How      string              `json:"how,omitempty"`
	Wrong    map[string][]string `json:"wrong,omitempty"`
	Flaky    []string            `json:"flaky,omitempty"`
	Seconds  [3]float64          `json:"seconds"`
	// Still says of a change of the order that the rule sees no other order. Such a change tries that.
	Still bool `json:"still,omitempty"`
}

// process is one recorded group of tests. local is the hash of each declaration's own source alone, and limit how long a run with a change
// may take: many times as long as the one without, since a change can make a test wait for ever.
type process struct {
	tests  []string
	record *groups.Record
	local  map[string]string
	limit  time.Duration
}

type bench struct {
	trees     []string
	pkg, work string
	race      bool
	tags      []string
	limit     time.Duration
	beside    int
	// wanted are tests whose processes are recorded before others, where not all are.
	wanted      []string
	most, other int
	// stills counts the changes of the order of the code as it stands that leave the order as it is, and still is how many of them run.
	stills    atomic.Int64
	still     int
	options   analysis.Options
	was       *analysis.Binary
	program   *groups.Program
	base      string
	processes []*process
	users     users
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "plant:", err)
		os.Exit(1)
	}
}

func run() error {
	b := &bench{}
	var trees, tags, out, maker, only, chosen string
	var seed uint64
	var n, size, many, skip, each, order, bare int
	flag.StringVar(&trees, "trees", "", "checkouts of one commit, with commas between them; the program changes them and puts them back")
	flag.StringVar(&b.pkg, "package", "", "the package under test")
	flag.StringVar(&b.work, "work", "", "a directory for what the program builds")
	flag.StringVar(&out, "out", "", "the file that gets one line of JSON for each change")
	flag.StringVar(&tags, "tags", "", "build tags, with commas between them")
	flag.StringVar(&maker, "maker", "", "a test that runs first and alone; what it ran counts for every process, as where it makes a database that they copy")
	flag.StringVar(&only, "kinds", "", "make only changes whose kind holds this text")
	flag.StringVar(&chosen, "picks", "", "a file of changes that somebody chose, one in a line of JSON, which come before the n others")
	flag.BoolVar(&b.race, "race", false, "build with the race detector")
	flag.Uint64Var(&seed, "seed", 1, "what chooses the changes")
	flag.IntVar(&n, "n", 100, "how many changes to make")
	flag.IntVar(&size, "size", 10, "how many tests share a process")
	flag.IntVar(&many, "groups", 0, "how many processes to record, spread over the files; 0 for all")
	flag.IntVar(&skip, "skip", 0, "start that many groups later, so that another run records other ones")
	flag.IntVar(&each, "start", 4, "how many changes to make of each kind that changes what runs before the first test")
	flag.IntVar(&order, "order", 0, "how many start-up variables to write in a way in which their value depends on the order, before anything is recorded, with one change of the order for each")
	flag.IntVar(&bare, "bare", 0, "how many changes to make of the order of the code as it stands; n counts neither these nor those of -order")
	flag.IntVar(&b.most, "most", 60, "how many kept processes to run after a change at most")
	flag.IntVar(&b.other, "other", 6, "how many of the processes that the rule would run again to run after a change")
	flag.IntVar(&b.beside, "beside", 4, "how many processes of tests each checkout runs at once")
	flag.DurationVar(&b.limit, "timeout", 3*time.Minute, "how long one process may take; with a change it gets ten times what it took without, and no more than this")
	flag.Parse()
	ctx := context.Background()
	for _, tree := range strings.Split(trees, ",") {
		at, err := filepath.Abs(tree)
		if err != nil {
			return err
		}
		b.trees = append(b.trees, at)
	}
	if tags != "" {
		b.tags = strings.Split(tags, ",")
	}
	b.options = analysis.Options{Tags: b.tags, Race: b.race, Store: filepath.Join(b.work, "analysis")}
	began := time.Now()
	var err error
	if b.was, err = analysis.Load(ctx, b.trees[0], b.pkg, b.options); err != nil {
		return err
	}
	var ordered []change
	if order > 0 {
		p, err := prepare(b.was, rand.New(rand.NewPCG(seed, 97)), order)
		if err != nil {
			return err
		}
		restore, err := p.lay(b.trees[0], b.trees)
		defer func() {
			if err := restore(); err != nil {
				fmt.Fprintln(os.Stderr, "plant: the checkouts are not what they were:", err)
			}
		}()
		if err != nil {
			return err
		}
		if b.was, err = analysis.Load(ctx, b.trees[0], b.pkg, b.options); err != nil {
			return err
		}
		ordered, b.wanted = p.changes, p.tests
		fmt.Printf("prepared %d start-up variables, which %d tests use\n", len(ordered), len(b.wanted))
	}
	loaded := time.Now()
	b.base = filepath.Join(b.work, "base.test")
	tables, comes, text, err := b.build(ctx, b.trees[0], b.was, filepath.Join(b.work, "flags-base"), b.base)
	if err != nil {
		return fmt.Errorf("the unchanged program does not build: %w\n%s", err, text)
	}
	fmt.Printf("built with flags in %.0f s, %d declarations without a flag\n", time.Since(loaded).Seconds(), len(tables.Unmarked))
	started, err := groups.Started(b.base)
	if err != nil {
		return err
	}
	if b.program, err = groups.Of(b.was, started, comes); err != nil {
		return err
	}
	// The other checkouts are not built, so they are compared by their source.
	was, err := groups.Of(b.was, started, nil)
	if err != nil {
		return err
	}
	if b.program.Unknown != "" {
		return fmt.Errorf("nothing can be kept: %s", b.program.Unknown)
	}
	for _, tree := range b.trees[1:] {
		now, err := analysis.Load(ctx, tree, b.pkg, b.options)
		if err != nil {
			return err
		}
		p, err := groups.Of(now, started, nil)
		if err != nil {
			return err
		}
		if p.Build != was.Build || p.Start != was.Start || !same(p.Code, was.Code) {
			return fmt.Errorf("%s is not the same program as %s, so nothing can be compared between them", tree, b.trees[0])
		}
	}
	fmt.Printf("analysed %d checkouts in %.0f s with the build: %d tests, %d declarations, %d packages with start-up code\n", len(b.trees), time.Since(began).Seconds(), len(b.was.Tests), len(b.was.Uses), len(started))
	if err := b.recordAll(ctx, tables, size, many, skip, maker); err != nil {
		return err
	}
	b.users = b.usersOf()
	var picked []change
	if chosen != "" {
		if picked, err = picks(b.was, b.trees[0], chosen, b.pkg); err != nil {
			return err
		}
		for i := range picked {
			c := &picked[i]
			c.groups = len(b.users.of(c.reads, false))
			fmt.Printf("chosen: %s, %s: something that depends on %s ran in %d of %d processes\n", c.kind, c.decl, c.reads, c.groups, len(b.processes))
		}
	}
	chosenOnes := len(picked)
	if bare > 0 {
		b.still = bare
		others, err := orders(b.was, rand.New(rand.NewPCG(seed, 98)), bare)
		if err != nil {
			return err
		}
		ordered = append(ordered, others...)
	}
	for i := range ordered {
		ordered[i].groups = len(b.users.of(cmp.Or(ordered[i].reads, ordered[i].decl), false))
	}
	picked = append(picked, ordered...)
	if n > 0 {
		others, err := b.choose(rand.New(rand.NewPCG(seed, 9656)), n, each, only)
		if err != nil {
			return err
		}
		picked = append(picked, others...)
		n += chosenOnes + order + bare
	} else {
		n = chosenOnes + order + bare
	}
	if n == 0 {
		return errors.New("no change is to be made, so nothing can be compared")
	}
	log, err := os.Create(out)
	if err != nil {
		return err
	}
	defer log.Close()
	// Each checkout takes the next change. The list holds more than n, because some do not build.
	var mu sync.Mutex
	next, made, bares := 0, 0, 0
	take := func() (change, bool) {
		mu.Lock()
		defer mu.Unlock()
		for next < len(picked) && made < n {
			c := picked[next]
			next++
			if c.bare {
				if bares == bare {
					continue
				}
				bares++
			}
			return c, true
		}
		return change{}, false
	}
	var failed error
	var wg sync.WaitGroup
	for i, tree := range b.trees {
		wg.Go(func() {
			random := rand.New(rand.NewPCG(seed, uint64(i)))
			for {
				c, ok := take()
				if !ok {
					return
				}
				r, err := b.try(ctx, tree, filepath.Join(b.work, fmt.Sprintf("tree%d", i)), c, random)
				mu.Lock()
				if err != nil {
					failed = errors.Join(failed, err)
					made = n
				} else {
					if r.Skipped == "" && !(c.bare && r.Still) {
						made++
					} else if c.bare {
						bares--
					}
					data, _ := json.Marshal(r)
					fmt.Fprintln(log, string(data))
					fmt.Printf("%s %d: %s, %s: kept %d of %d, %d of %d others broke, wrong %v, in %.0f + %.0f + %.0f s %s\n", time.Now().UTC().Format(time.TimeOnly), made, r.Change, r.Decl,
						r.Kept[today], r.Groups, r.Broke, r.Others, r.Wrong, r.Seconds[0], r.Seconds[1], r.Seconds[2], r.Skipped)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return failed
}

func same(x, y map[string]string) bool {
	if len(x) != len(y) {
		return false
	}
	for k, v := range x {
		if y[k] != v {
			return false
		}
	}
	return true
}

// build makes the program of a checkout with flags.
func (b *bench) build(ctx context.Context, tree string, now *analysis.Binary, out, to string) (*flags.Tables, groups.Comes, string, error) {
	// The go command links nothing where the program is there already, and then it leaves nothing to read.
	if err := errors.Join(os.RemoveAll(out), os.RemoveAll(to)); err != nil {
		return nil, nil, "", err
	}
	overlay, tables, err := flags.Write(out, now)
	if err != nil {
		return nil, nil, "", err
	}
	work, err := os.MkdirTemp(os.Getenv("GOTMPDIR"), "plant")
	if err != nil {
		return nil, nil, "", err
	}
	defer func() { _ = os.RemoveAll(work) }()
	args := append([]string{"test", "-c", "-vet=off", "-work", "-overlay=" + overlay, "-o", to}, flags.Compile(os.Getenv("GOFLAGS"))...)
	if b.race {
		args = append(args, "-race")
	}
	if len(b.tags) > 0 {
		args = append(args, "-tags="+strings.Join(b.tags, ","))
	}
	name, env := tables.Go()
	cmd := exec.CommandContext(ctx, name, append(args, b.pkg)...)
	cmd.Dir = tree
	cmd.Env = append(append(cmd.Environ(), env...), "GOTMPDIR="+work)
	text, err := cmd.CombinedOutput()
	if err != nil {
		return nil, nil, strings.TrimSpace(string(text)), err
	}
	made, err := compiled.Left(work, now.Path+".test", groups.Own(now))
	if err == nil && made == nil {
		err = errors.New("the go command left nothing of what it linked")
	}
	if err != nil {
		return nil, nil, "", err
	}
	return tables, made.Say, "", nil
}

var ended = regexp.MustCompile(`(?m)^\x16?--- (PASS|FAIL|SKIP): (\S+)`)

// result is what came of one process. All of its tests have to be in passed for it to have passed.
type result struct {
	passed bool
	failed []string
	how    string
}

// execute runs the tests in one process of the program, in the directory of the package in a checkout.
func (b *bench) execute(ctx context.Context, tree, program string, tests []string, limit time.Duration, record string) result {
	quoted := make([]string, len(tests))
	for i, name := range tests {
		quoted[i] = regexp.QuoteMeta(name)
	}
	ctx, stop := context.WithTimeout(ctx, limit+30*time.Second)
	defer stop()
	cmd := exec.CommandContext(ctx, program, "-test.v=test2json", "-test.count=1", "-test.parallel=4", "-test.timeout="+limit.String(), "-test.run=^("+strings.Join(quoted, "|")+")$")
	cmd.Dir = filepath.Join(tree, b.dir())
	cmd.WaitDelay = 10 * time.Second
	if record != "" {
		cmd.Env = append(os.Environ(), flags.DirVariable+"="+record)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	r := result{}
	good := map[string]bool{}
	for _, m := range ended.FindAllStringSubmatch(out.String(), -1) {
		if m[1] != "FAIL" && !strings.Contains(m[2], "/") {
			good[m[2]] = true
		}
	}
	for _, name := range tests {
		if !good[name] {
			r.failed = append(r.failed, name)
		}
	}
	if r.passed = err == nil && len(r.failed) == 0; r.passed {
		return r
	}
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") || strings.Contains(line, "--- FAIL") || strings.Contains(line, "DATA RACE") {
			r.how = strings.TrimSpace(strings.Trim(line, "\x16"))
			break
		}
	}
	r.how = cmp.Or(r.how, fmt.Sprint(err))
	r.how = r.how[:min(160, len(r.how))]
	return r
}

// dir is the directory of the package under test from the top of a checkout that b.trees name.
func (b *bench) dir() string {
	for _, p := range b.was.Packages {
		if rel, err := filepath.Rel(b.trees[0], p.Dir); err == nil && (p.Path == b.was.Path || p.Path == b.was.Path+"_test") {
			return rel
		}
	}
	panic("the program has no package of " + b.was.Path)
}

// recordAll runs the groups of the unchanged program and records each. A test that fails without any change is left out.
func (b *bench) recordAll(ctx context.Context, tables *flags.Tables, size, many, skip int, maker string) error {
	began := time.Now()
	local := map[string]string{}
	for _, u := range b.was.Uses {
		local[u.ID] = u.Local
	}
	var rests []*groups.Record
	one := func(i int, tests []string) (*process, []string, error) {
		for range 3 {
			dir := filepath.Join(b.work, "ran", fmt.Sprint(i))
			if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o755), flags.Ready(dir)); err != nil {
				return nil, nil, err
			}
			began := time.Now()
			r := b.execute(ctx, b.trees[0], b.base, tests, b.limit, dir)
			limit := min(b.limit, max(20*time.Second, 10*time.Since(began)))
			if !r.passed {
				if len(r.failed) == 0 || len(r.failed) == len(tests) {
					return nil, r.failed, nil
				}
				tests = slices.DeleteFunc(slices.Clone(tests), func(t string) bool { return slices.Contains(r.failed, t) })
				continue
			}
			ran, err := tables.Read(dir)
			if err != nil {
				return nil, nil, err
			}
			record, err := b.program.Record(tests, ran, rests...)
			if err != nil {
				return nil, nil, err
			}
			p := &process{tests: tests, record: record, local: map[string]string{}, limit: limit}
			for id := range record.Ran {
				p.local[id] = local[id]
			}
			return p, nil, nil
		}
		return nil, tests, nil
	}
	if maker != "" {
		p, _, err := one(0, []string{maker})
		if err != nil {
			return err
		}
		if p == nil {
			return fmt.Errorf("%s does not pass alone, so it makes nothing that others can use", maker)
		}
		rests = []*groups.Record{p.record}
		fmt.Printf("%s ran %d declarations, which count for every process\n", maker, len(p.record.Ran))
	}
	all := groups.Cut(groups.InOrder(b.was, b.was.Tests), size)
	picked := all
	if many > 0 && many < len(all) {
		picked = nil
		taken := map[int]bool{}
		take := func(i int) {
			if i >= 0 && !taken[i] && len(picked) < many {
				taken[i], picked = true, append(picked, all[i])
			}
		}
		for _, test := range b.wanted {
			take(slices.IndexFunc(all, func(tests []string) bool { return slices.Contains(tests, test) }))
		}
		for i := range many {
			take((i*len(all)/many + skip) % len(all))
		}
	}
	found := make([]*process, len(picked))
	var mu sync.Mutex
	var failed error
	var left []string
	b.each(len(picked), b.beside*len(b.trees), func(i int) {
		p, bad, err := one(i+1, picked[i])
		mu.Lock()
		defer mu.Unlock()
		found[i], failed, left = p, errors.Join(failed, err), append(left, bad...)
	})
	if failed != nil {
		return failed
	}
	tests := 0
	every := map[string]bool{}
	smallest, largest := 1<<30, 0
	for _, p := range found {
		if p != nil {
			b.processes = append(b.processes, p)
			tests += len(p.tests)
			smallest, largest = min(smallest, len(p.record.Ran)), max(largest, len(p.record.Ran))
			for id := range p.record.Ran {
				every[id] = true
			}
		}
	}
	if len(b.processes) == 0 {
		return errors.New("no process of the unchanged program passed, so nothing can be compared")
	}
	fmt.Printf("recorded %d of %d processes with %d tests in %.0f s; each ran %d to %d declarations, together %d; left out: %v\n", len(b.processes), len(all), tests, time.Since(began).Seconds(), smallest, largest, len(every), left)
	return nil
}

func (b *bench) each(n, beside int, f func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, beside)
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			f(i)
		})
	}
	wg.Wait()
}

// users says in which of the recorded processes something ran that depends on a declaration.
type users struct {
	uses []analysis.Use
	at   map[string]int
	back [][]int
	ran  map[string][]int
	all  int
}

func (b *bench) usersOf() users {
	u := users{uses: b.was.Uses, at: map[string]int{}, back: make([][]int, len(b.was.Uses)), ran: map[string][]int{}, all: len(b.processes)}
	for i, use := range u.uses {
		u.at[use.ID] = i
		for _, j := range use.Refs {
			u.back[j] = append(u.back[j], i)
		}
	}
	for i, p := range b.processes {
		for id := range p.record.Ran {
			u.ran[id] = append(u.ran[id], i)
		}
	}
	return u
}

func isCode(u analysis.Use) bool { return u.Kind == "func" || u.Kind == "method" || u.Kind == "init" }

// of are the processes in which something ran that is, or shows, this declaration. With itself a function counts only where it ran.
func (u users) of(id string, itself bool) map[int]bool {
	i, ok := u.at[id]
	if !ok {
		return nil
	}
	in := map[int]bool{}
	for _, p := range u.ran[id] {
		in[p] = true
	}
	if isCode(u.uses[i]) && itself {
		return in
	}
	seen, todo := map[int]bool{i: true}, []int{i}
	for len(todo) > 0 && len(in) < u.all {
		j := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, k := range u.back[j] {
			if seen[k] {
				continue
			}
			seen[k] = true
			for _, p := range u.ran[u.uses[k].ID] {
				in[p] = true
			}
			if !isCode(u.uses[k]) {
				todo = append(todo, k)
			}
		}
	}
	return in
}

// choose puts the changes into an order in which the kinds take turns, and in each kind those that few processes depend on, some and
// many. One on which every process depends tells nothing where it is no start-up code, and one that no test can reach does not either.
func (b *bench) choose(random *rand.Rand, n, each int, only string) ([]change, error) {
	at := b.users.at
	var roots []int32
	for _, p := range b.processes {
		for _, ids := range p.record.Tests {
			for _, id := range ids {
				roots = append(roots, int32(at[id]))
			}
		}
	}
	reached := map[int]bool{}
	for _, i := range analysis.Closure(b.was.Uses, roots...) {
		reached[int(i)] = true
	}
	dependants := func(id string, itself bool) int { return len(b.users.of(id, itself)) }
	all, err := changes(b.was)
	if err != nil {
		return nil, err
	}
	total := len(b.processes)
	bucket := func(d int) int {
		switch {
		case d == 0:
			return 0
		case d <= max(1, total/20):
			return 1
		case d <= total/3:
			return 2
		case d < total:
			return 3
		}
		return 4
	}
	places := map[string]*[5][]change{}
	for _, c := range all {
		if !strings.Contains(c.kind, only) || !reached[at[c.decl]] && !b.was.Uses[at[c.decl]].Runs {
			continue
		}
		c.groups = dependants(c.decl, c.kind == panics || c.kind == returns)
		k := bucket(c.groups)
		if k == 4 && !slices.Contains(startKinds, c.kind) {
			continue
		}
		if places[c.kind] == nil {
			places[c.kind] = &[5][]change{}
		}
		places[c.kind][k] = append(places[c.kind][k], c)
	}
	first, err := start(b.was, func(id string) int { return dependants(id, false) }, random, each)
	if err != nil {
		return nil, err
	}
	first = slices.DeleteFunc(first, func(c change) bool { return !strings.Contains(c.kind, only) })
	kinds := make([]string, 0, len(places))
	for kind, of := range places {
		kinds = append(kinds, kind)
		fmt.Printf("%-75s %5d none, %5d few, %5d some, %5d many, %5d all\n", kind, len(of[0]), len(of[1]), len(of[2]), len(of[3]), len(of[4]))
		for k := range of {
			random.Shuffle(len(of[k]), func(i, j int) { of[k][i], of[k][j] = of[k][j], of[k][i] })
		}
	}
	slices.Sort(kinds)
	// Few, some and many are where a change breaks one process and leaves others kept. None is where a flag that is missing shows.
	turns := []int{1, 2, 3, 1, 2, 0, 3}
	var out []change
	taken := map[string]int{}
	for round := 0; len(out) < 3*n && round < 20*n; round++ {
		for _, kind := range kinds {
			if (kind == loud || kind == initCut) && taken[kind] >= each {
				continue
			}
			of, found := places[kind], false
			for turn := range 5 {
				k := turns[(round+turn)%len(turns)]
				if turn == 4 {
					k = 4
				}
				if len(of[k]) > 0 {
					out, of[k] = append(out, of[k][0]), of[k][1:]
					found = true
					break
				}
			}
			if found {
				taken[kind]++
			}
		}
	}
	// The changes of the start stand first in the list, one in each five.
	for i, c := range first {
		out = slices.Insert(out, min(len(out), i*5), c)
	}
	if len(out) == 0 {
		return nil, errors.New("no change can be made, so nothing can be compared")
	}
	return out, nil
}

// keeps asks every rule which processes it would leave out.
func (b *bench) keeps(now *groups.Program, uses []analysis.Use, local map[string]string) map[string][]bool {
	at := make(map[string]int, len(uses))
	for i, u := range uses {
		at[u.ID] = i
	}
	// shows says whether the source of a declaration, or of a type or a constant that it mentions, is not what it was.
	known := map[string]bool{}
	shows := func(id string) bool {
		if changed, ok := known[id]; ok {
			return changed
		}
		i, there := at[id]
		changed := !there
		if there {
			seen, todo := map[int]bool{i: true}, []int{i}
			for len(todo) > 0 && !changed {
				j := todo[len(todo)-1]
				todo = todo[:len(todo)-1]
				was, held := b.users.at[uses[j].ID]
				changed = !held || b.was.Uses[was].Local != uses[j].Local
				for _, k := range uses[j].Refs {
					if k := int(k); !seen[k] && !isCode(uses[k]) && !uses[k].Var {
						seen[k], todo = true, append(todo, k)
					}
				}
			}
		}
		known[id] = changed
		return changed
	}
	out := map[string][]bool{}
	for _, rule := range rules {
		out[rule] = make([]bool, len(b.processes))
	}
	for i, p := range b.processes {
		out[today][i], _ = p.record.Holds(now)
		blind := *p.record
		blind.Ran, blind.Places, blind.Numbers = nil, nil, nil
		out[noRan][i], _ = blind.Holds(now)
		out[noMention][i] = p.record.Build == now.Build && p.record.Start == now.Start
		for id, was := range p.local {
			out[noMention][i] = out[noMention][i] && local[id] == was
		}
		blind = *p.record
		blind.Start = now.Start
		out[noNew][i], _ = blind.Holds(now)
		out[noStart][i] = p.record.Build == now.Build
		for id, was := range p.record.Ran {
			if !out[noStart][i] {
				break
			}
			// A function inside the first value of a variable says that it ran under the variable's name.
			if j, ok := b.users.at[id]; ok && b.was.Uses[j].Kind != "init" && !b.was.Uses[j].Var && now.Code[id] != was {
				out[noStart][i] = !shows(id)
			}
		}
	}
	return out
}

func (b *bench) try(ctx context.Context, tree, work string, c change, random *rand.Rand) (r report, err error) {
	r = report{Change: c.kind, Decl: c.decl, Groups: len(b.processes), Depend: c.groups}
	rel := func(name string) string {
		at, _ := filepath.Rel(b.trees[0], name)
		return filepath.Join(tree, at)
	}
	c.file = rel(c.file)
	more := map[string]string{}
	for name, text := range c.more {
		more[rel(name)] = text
	}
	c.more = more
	gone := make([]string, len(c.gone))
	for i, name := range c.gone {
		gone[i] = rel(name)
	}
	c.gone = gone
	began := time.Now()
	restore, err := c.write()
	if err != nil {
		return r, err
	}
	defer func() { err = errors.Join(err, restore()) }()
	now, err := analysis.Load(ctx, tree, b.pkg, b.options)
	if err != nil {
		r.Skipped = "it cannot be analysed: " + err.Error()[:min(200, len(err.Error()))]
		return r, nil
	}
	if now.Unknown != "" {
		r.Skipped = "it does not compile: " + now.Unknown[:min(200, len(now.Unknown))]
		return r, nil
	}
	r.Seconds[0] = time.Since(began).Seconds()
	began = time.Now()
	binary := filepath.Join(work, "changed.test")
	_, comes, text, err := b.build(ctx, tree, now, filepath.Join(work, "flags"), binary)
	if err != nil {
		r.Skipped = "it does not compile: " + cmp.Or(text, err.Error())[:min(300, len(cmp.Or(text, err.Error())))]
		return r, nil
	}
	r.Seconds[1] = time.Since(began).Seconds()
	started, err := groups.Started(binary)
	if err != nil {
		return r, err
	}
	program, err := groups.Of(now, started, comes)
	if err != nil {
		r.Skipped = "it cannot be read: " + err.Error()
		return r, nil
	}
	local := map[string]string{}
	for _, u := range now.Uses {
		local[u.ID] = u.Local
	}
	r.Still = strings.HasPrefix(c.kind, orderKind) && program.Start == b.program.Start
	if r.Still && c.bare && b.stills.Add(1) > int64(b.still) {
		r.Skipped = "it leaves everything that starts in its order"
		return r, nil
	}
	kept := b.keeps(program, now.Uses, local)
	r.Kept = map[string]int{}
	for rule, list := range kept {
		for _, k := range list {
			if k {
				r.Kept[rule]++
			}
		}
	}
	began = time.Now()
	defer func() { r.Seconds[2] = time.Since(began).Seconds() }()
	var keep, rest []int
	for i := range b.processes {
		if kept[today][i] {
			keep = append(keep, i)
		} else {
			rest = append(rest, i)
		}
	}
	random.Shuffle(len(keep), func(i, j int) { keep[i], keep[j] = keep[j], keep[i] })
	random.Shuffle(len(rest), func(i, j int) { rest[i], rest[j] = rest[j], rest[i] })
	// Those that depend on what changed come first: another one cannot show that the change matters.
	first := b.users.of(cmp.Or(c.reads, c.decl), c.kind == panics || c.kind == returns)
	slices.SortStableFunc(rest, func(i, j int) int {
		switch {
		case first[i] == first[j]:
			return 0
		case first[i]:
			return -1
		}
		return 1
	})
	keep, rest = keep[:min(len(keep), b.most)], rest[:min(len(rest), b.other)]
	results := make([]result, len(b.processes))
	both := slices.Concat(rest, keep)
	b.each(len(both), b.beside, func(k int) {
		results[both[k]] = b.execute(ctx, tree, binary, b.processes[both[k]].tests, b.processes[both[k]].limit, "")
	})
	r.KeptRan, r.Others, r.Wrong = len(keep), len(rest), map[string][]string{}
	for _, i := range keep {
		r.KeptTest += len(b.processes[i].tests)
	}
	for _, i := range both {
		if results[i].passed {
			continue
		}
		isKept := slices.Contains(keep, i)
		name := b.processes[i].tests[0] + ": " + results[i].how
		// One of the processes that run again counts as broken as soon as it fails, but for a rule to be wrong it has to
		// fail again and again with the change and never without it.
		if !isKept {
			r.Broke++
			r.How = cmp.Or(r.How, name)
		}
		var blamed []string
		for _, rule := range rules {
			if kept[rule][i] {
				blamed = append(blamed, rule)
			}
		}
		if len(blamed) == 0 {
			continue
		}
		with, without := b.compare(ctx, tree, binary, b.processes[i], isKept)
		if with > 0 && without == 0 {
			for _, rule := range blamed {
				r.Wrong[rule] = append(r.Wrong[rule], name)
			}
		} else {
			r.Flaky = append(r.Flaky, fmt.Sprintf("%s: fails %d times with the change and %d without", name, with, without))
		}
	}
	return r, nil
}

// compare runs a process again with the change and without it, in turn. Three failures against three passes are enough. For a kept
// process it goes on where that is not clear, because one that takes the changed path in one run of three can well pass three times.
func (b *bench) compare(ctx context.Context, tree, binary string, p *process, kept bool) (with, without int) {
	most := 3
	if kept {
		most = 20
	}
	for n := 1; n <= most; n++ {
		if !b.execute(ctx, tree, binary, p.tests, p.limit, "").passed {
			with++
		}
		if !b.execute(ctx, b.trees[0], b.base, p.tests, p.limit, "").passed {
			without++
		}
		if n == 3 && with == 3 && without == 0 {
			break
		}
	}
	return with, without
}
