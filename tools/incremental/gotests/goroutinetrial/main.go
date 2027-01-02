// Command goroutinetrial measures for INFRA-9656 what marks cost that say which goroutine ran a function. It builds the test program of one
// package without marks and with the forms of marks that flags.FormVariable chooses, and runs the forms in turn, round after round, each time
// with the same tests.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "goroutinetrial:", err)
		os.Exit(1)
	}
}

type form struct {
	name, program string
	tables        *flags.Tables
}

type variant struct {
	name   string
	form   *form
	record bool
}

func run() error {
	var dir, pkg, work, tags, forms, variants, shard, skipFile, only, between string
	var race bool
	var rounds int
	var limit time.Duration
	flag.StringVar(&dir, "dir", ".", "the directory of the module in which the go command runs")
	flag.StringVar(&pkg, "pkg", "", "the package, as the go command names it from dir")
	flag.StringVar(&work, "work", "", "a directory for the programs and what they write")
	flag.StringVar(&tags, "tags", "", "build tags, separated by commas")
	flag.BoolVar(&race, "race", false, "build with the race detector")
	flag.StringVar(&forms, "forms", "plain,process,goroutine", "the forms to build: plain, process, goroutine, tests")
	flag.StringVar(&variants, "runs", "plain,process,goroutine-off,goroutine-on", "what runs in each round: a form, with -off or -on where it has marks")
	flag.IntVar(&rounds, "rounds", 5, "how many rounds")
	flag.StringVar(&shard, "shard", "", "index/count: the tests whose place in the program's list falls to this shard, as rules_go chooses them")
	flag.StringVar(&skipFile, "skip", "", "a file with names of tests that the shard leaves out, one in each line")
	flag.StringVar(&only, "run", "", "the tests to run, as -test.run takes them, where no shard is given")
	flag.StringVar(&between, "between", "", "a shell command that runs before each run, and whose time does not count")
	flag.DurationVar(&limit, "timeout", 25*time.Minute, "how long one run may take")
	flag.Parse()
	if pkg == "" || work == "" {
		return errors.New("-pkg and -work are needed")
	}
	ctx := context.Background()
	var err error
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if work, err = filepath.Abs(work); err != nil {
		return err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	var tagList []string
	if tags != "" {
		tagList = strings.Split(tags, ",")
	}
	began := time.Now()
	b, err := analysis.Load(ctx, dir, pkg, analysis.Options{Tags: tagList, Race: race, Store: filepath.Join(work, "analysis")})
	if err != nil {
		return fmt.Errorf("analysis: %w", err)
	}
	fmt.Printf("A analysis %.1f s, %d packages\n", time.Since(began).Seconds(), len(b.Packages))
	built := map[string]*form{}
	for _, name := range strings.Split(forms, ",") {
		f, err := build(ctx, dir, pkg, work, name, b, race, tagList)
		if err != nil {
			return fmt.Errorf("form %s: %w", name, err)
		}
		built[name] = f
	}
	var runs []variant
	for _, name := range strings.Split(variants, ",") {
		base, state, _ := strings.Cut(name, "-")
		f := built[base]
		if f == nil || (base == "plain") != (state == "") || state != "" && state != "on" && state != "off" {
			return fmt.Errorf("no run %q of the forms %s", name, forms)
		}
		runs = append(runs, variant{name, f, state == "on"})
	}
	pkgDir := filepath.Join(dir, pkg)
	tests, err := chosen(built[runs[0].form.name].program, pkgDir, shard, skipFile, only)
	if err != nil {
		return err
	}
	fmt.Printf("T %d tests: %s\n", len(tests), strings.Join(tests, " "))
	pattern := "^(" + strings.Join(quoted(tests), "|") + ")$"
	if len(tests) == 0 {
		return errors.New("no test chosen")
	}
	seconds := map[string][]float64{}
	for round := 1; round <= rounds; round++ {
		for i := range runs {
			v := runs[(i+round-1)%len(runs)]
			if between != "" {
				if out, err := exec.Command("bash", "-c", between).CombinedOutput(); err != nil {
					fmt.Printf("W between: %v %s\n", err, bytes.TrimSpace(out))
				}
			}
			s, err := once(v, pkgDir, pattern, limit, work, round)
			if err != nil {
				return err
			}
			seconds[v.name] = append(seconds[v.name], s)
		}
	}
	plain := median(seconds["plain"])
	for _, v := range runs {
		m := median(seconds[v.name])
		line := fmt.Sprintf("M %s median %.3f s of %v", v.name, m, seconds[v.name])
		if plain > 0 && v.name != "plain" {
			line += fmt.Sprintf(", %+.1f %% against plain", 100*(m-plain)/plain)
		}
		fmt.Println(line)
	}
	return nil
}

// build makes the test program of one form.
func build(ctx context.Context, dir, pkg, work, name string, b *analysis.Binary, race bool, tags []string) (*form, error) {
	began := time.Now()
	f := &form{name: name, program: filepath.Join(work, name+".test")}
	args := []string{"test", "-c", "-vet=off", "-o", f.program}
	if race {
		args = append(args, "-race")
	}
	if len(tags) > 0 {
		args = append(args, "-tags="+strings.Join(tags, ","))
	}
	if name == "plain" {
		cmd := exec.CommandContext(ctx, "go", append(args, "-ldflags=-w", "-gcflags=all=-dwarf=false", pkg)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("%w\n%s", err, out)
		}
		fmt.Printf("B %s %.1f s\n", name, time.Since(began).Seconds())
		return f, nil
	}
	value := map[string]string{"process": "", "goroutine": "goroutine", "tests": "tests"}
	chosen, ok := value[name]
	if !ok {
		return nil, fmt.Errorf("no form %q", name)
	}
	if err := os.Setenv(flags.FormVariable, chosen); err != nil {
		return nil, err
	}
	overlay, tables, err := flags.Write(filepath.Join(work, "copies-"+name), b)
	if err != nil {
		return nil, err
	}
	if tables.Deaf != "" {
		return nil, fmt.Errorf("deaf: %s", tables.Deaf)
	}
	tmp, err := os.MkdirTemp(work, "tmp-"+name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	args = append(append(args, "-work", "-overlay="+overlay), tables.Compile(os.Getenv("GOFLAGS"), dir)...)
	goName, env := tables.Go()
	cmd := exec.CommandContext(ctx, goName, append(args, pkg)...)
	cmd.Dir = dir
	cmd.Env = append(append(cmd.Environ(), env...), "GOTMPDIR="+tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w\n%s", err, out)
	}
	compiledAt := time.Now()
	made, err := compiled.Left(tmp, f.program, groups.Own(b))
	if err == nil && made == nil {
		err = errors.New("the go command left nothing of what it linked")
	}
	if err != nil {
		return nil, err
	}
	defer made.Release()
	started, err := groups.Started(f.program)
	if err != nil {
		return nil, err
	}
	p, err := groups.Of(b, started, func(home compiled.Home) (*compiled.Said, error) { return made.Say(home) })
	if err != nil {
		return nil, err
	}
	if err := tables.Linked(f.program, p.Counters, p.Uncounted); err != nil {
		return nil, err
	}
	ids := 0
	for _, list := range tables.IDs {
		ids += len(list)
	}
	fmt.Printf("B %s %.1f s to build, %.1f s to read; %d marked declarations, %d without a mark, %d counters, unknown: %q\n", name,
		compiledAt.Sub(began).Seconds(), time.Since(compiledAt).Seconds(), ids, len(tables.Unmarked), len(p.Counters), p.Unknown)
	f.tables = tables
	return f, nil
}

// chosen gives the tests to run, in the order of the program's list.
func chosen(program, dir, shard, skipFile, only string) ([]string, error) {
	pattern := cmp.Or(only, ".")
	cmd := exec.Command(program, "-test.list", pattern)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("-test.list: %w", err)
	}
	var all []string
	for line := range strings.Lines(string(out)) {
		if name := strings.TrimSpace(line); strings.HasPrefix(name, "Test") {
			all = append(all, name)
		}
	}
	if shard == "" {
		return all, nil
	}
	a, c, _ := strings.Cut(shard, "/")
	index, err1 := strconv.Atoi(a)
	count, err2 := strconv.Atoi(c)
	if err := errors.Join(err1, err2); err != nil || count < 1 || index >= count {
		return nil, fmt.Errorf("no shard %q", shard)
	}
	skip := map[string]bool{}
	if skipFile != "" {
		data, err := os.ReadFile(skipFile)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(data)) {
			skip[strings.TrimSpace(line)] = true
		}
	}
	var tests []string
	for i, name := range all {
		if i%count == index && !skip[name] {
			tests = append(tests, name)
		}
	}
	fmt.Printf("S shard %s of %d tests in the list: %d, skipped %d\n", shard, len(all), len(tests), len(slices.DeleteFunc(slices.Clone(all), func(n string) bool { return !skip[n] })))
	return tests, nil
}

var ended = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (\S+)`)

// once runs one variant and says how long it took.
func once(v variant, dir, pattern string, limit time.Duration, work string, round int) (float64, error) {
	ctx, stop := context.WithTimeout(context.Background(), limit+time.Minute)
	defer stop()
	cmd := exec.CommandContext(ctx, v.form.program, "-test.count=1", "-test.v", "-test.timeout="+limit.String(), "-test.run="+pattern)
	cmd.Dir = dir
	cmd.WaitDelay = 10 * time.Second
	rec := ""
	if v.record {
		rec = filepath.Join(work, "rec", fmt.Sprintf("%s-%d", v.name, round))
		if err := errors.Join(os.MkdirAll(rec, 0o755), flags.Ready(rec)); err != nil {
			return 0, err
		}
		cmd.Env = append(os.Environ(), flags.DirVariable+"="+rec)
	} else {
		cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, flags.DirVariable+"=") })
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	began := time.Now()
	err := cmd.Run()
	wall := time.Since(began).Seconds()
	counts := map[string]int{}
	var failed []string
	for _, m := range ended.FindAllStringSubmatch(out.String(), -1) {
		if !strings.Contains(m[2], "/") {
			counts[m[1]]++
			if m[1] == "FAIL" {
				failed = append(failed, m[2])
			}
		}
	}
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	used := 0.0
	if cmd.ProcessState != nil {
		used = (cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()).Seconds()
	}
	line := fmt.Sprintf("R %d %s %.3f s cpu %.1f s exit %d pass %d fail %d skip %d", round, v.name, wall, used, code, counts["PASS"], counts["FAIL"], counts["SKIP"])
	if rec != "" {
		line += " " + recorded(v, rec, round == 1)
	}
	fmt.Println(line)
	if len(failed) > 0 {
		fmt.Printf("F %d %s failed: %s\n", round, v.name, strings.Join(failed, " "))
	}
	if err != nil && len(failed) == 0 {
		tail := out.String()
		tail = tail[max(0, len(tail)-1500):]
		fmt.Printf("E %d %s: %v\n%s\n", round, v.name, err, tail)
	}
	_ = os.WriteFile(filepath.Join(work, fmt.Sprintf("out-%s-%d.txt", v.name, round)), out.Bytes(), 0o644)
	return wall, nil
}

// recorded says how large the record of a run is, and in the first round what it holds.
func recorded(v variant, rec string, look bool) string {
	var files, size int64
	entries, _ := os.ReadDir(rec)
	tests := 0
	for _, e := range entries {
		if e.Name() == "told" {
			continue
		}
		if info, err := e.Info(); err == nil {
			files++
			size += info.Size()
		}
		if strings.HasPrefix(e.Name(), "test-") {
			tests++
		}
	}
	said := fmt.Sprintf("record %d files %d bytes, %d of tests", files, size, tests)
	if !look {
		return said
	}
	if all, err := v.form.tables.Read(rec); err != nil {
		said += fmt.Sprintf("; the process record: %v", err)
	} else {
		said += fmt.Sprintf("; the process record holds %d declarations", len(all.Ran))
	}
	if v.form.name == "tests" {
		per, err := v.form.tables.Tests(rec)
		if err != nil {
			return said + fmt.Sprintf("; the records of tests: %v", err)
		}
		names := make([]string, 0, len(per))
		for name := range per {
			names = append(names, name)
		}
		slices.SortFunc(names, func(a, b string) int { return cmp.Compare(len(per[a]), len(per[b])) })
		if len(names) > 0 {
			lo, mid, hi := names[0], names[len(names)/2], names[len(names)-1]
			said += fmt.Sprintf("; %d tests with a record: fewest %d (%q), median %d (%q), most %d (%q)", len(names), len(per[lo]), lo, len(per[mid]), mid, len(per[hi]), hi)
		}
		w := bufio.NewWriter(must(os.Create(rec + ".counts")))
		for _, name := range names {
			fmt.Fprintf(w, "%d\t%s\n", len(per[name]), name)
		}
		_ = w.Flush()
	}
	return said
}

func must(f *os.File, err error) *os.File {
	if err != nil {
		panic(err)
	}
	return f
}

func quoted(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = regexp.QuoteMeta(n)
	}
	return out
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}
