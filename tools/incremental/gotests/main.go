// Command gotests is the engine's plug-in for Go tests (tools/incremental/engine). It runs about ten neighbouring tests of a package in
// one process, and leaves a process out where nothing that it used is another one now.
//
//	incremental-engine run --store <dir> -- gotests [-tags <list>] [-race] [-keep <dir>] [-p <n>] [-timeout <duration>] [<package>...]
//
// It asks nothing of the project but that go test works in it. Each function of the project's own code begins with a look at one byte,
// so the process itself says which of them ran (package flags). Go's own packages say which files, directories, links and variables it asked
// for, from its first statement to its last, and which programs it started. What a process has to run again for is in package groups.
//
// What counts of a function is what the compiler made of it, and not its source (package compiled). So an edit that the compiler makes nothing of
// runs nothing, and a function that puts a variable on the heap because of another one, which nobody ran, counts as changed. A process of a
// program with C or assembly of the project's own is kept only while the built program is the same file.
//
// For each package there is a unit "program <package>", which says what the test program is made of, and one for each process of tests, by
// the package and the first test in it. So an edit that changes nothing in a program but a comment ends there. One more unit compiles all packages
// that have no tests, because go test does so too (untested.go).
//
// Nobody here hears these, and go test does not either:
//   - which files a program uses that a test started. Such a process is kept only while the built test program is the same file, which is all
//     that go test asks for, and a change of a file that only the started program reads goes unnoticed. The file of the started program
//     counts. Only where a test starts its own program again is that one heard too, and where it can't be, it counts as any other program;
//   - code that looks through all variables with os.Environ, or a variable that only a started program reads;
//   - a file that code opens with a system call of its own, past packages os and syscall, as golang.org/x/sys does;
//   - files, variables and shared libraries that C code asks for, and the extended attributes of a file;
//   - what a server answers, the time, chance, the number of processors, what the system says of a single process, and devices.
//
// go test runs a package again when a file that it read has another time. This plug-in does that only for a process that asked for the time of that file.
//
// go test does not hear either what an init function or a TestMain reads before or after the tests. This plug-in does. The result is that of
// the tests and not that of go vet, which go test runs first.
//
// Where a package has a target of Bazel (-bazel), its processes rest also on how Bazel builds and starts that one (package steps).
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// options are how the go command builds.
type options struct {
	tags string
	race bool
}

func (o options) args() []string {
	var out []string
	if o.tags != "" {
		out = append(out, "-tags="+o.tags)
	}
	if o.race {
		out = append(out, "-race")
	}
	return out
}

func (o options) analysis(keep string) analysis.Options {
	out := analysis.Options{Store: keep, Race: o.race}
	if o.tags != "" {
		out.Tags = strings.Split(o.tags, ",")
	}
	return out
}

type plugin struct {
	root     string
	keep     string
	says     string
	patterns []string
	options  options
	// size is how many tests share a process, more or less, parallel how many of them run at the same time, and time how long
	// one process may take.
	size, parallel int
	time           time.Duration
	// makers are the tests that run first and alone. made is a command that names what they made and is there now, and making guards the
	// notes of that (made.go).
	makers []maker
	made   string
	making sync.Mutex
	// targets are the targets of Bazel, by package (bazel.go).
	targets map[string]target
	// skip matches the tests that nobody runs, as the flag of go test does.
	skip *regexp.Regexp
	// set are the variables that the tests of a package get beside those of this process, by the package.
	set map[string][]variable
	// args are the arguments that the test program of a package gets behind those of this plug-in, by the package.
	args map[string][]string
	// where are the variables and the files that only say where something is, such as a server or this machine.
	where []string
	// goRoot is the directory of the Go that builds here.
	goRoot func() string
	// left counts the processes of this run that asked for one of them, by its name.
	left map[string]int
	// shard and shards choose one of several parts of the groups, for machines that share the work.
	shard, shards uint64
	began         time.Time
	say           *speaker
	// processes holds a place for each process of tests, and builds one for each package that is analysed or built.
	processes, builds chan struct{}

	mu sync.Mutex
	// units are those of the newest list, by name.
	units map[string]work
	// binaries are of each package, for as long as this program lives or until its unit runs again.
	binaries map[string]func() (*binary, error)
	// gaps are what changed behind the processes of each program that was analysed, and ended the units that ran (behind.go).
	gaps    map[string]map[string]gap
	ended   map[string]bool
	behinds sync.WaitGroup
	// unsure are the notes of what nobody knows of a process, by program and unit, sure the answer that says whether its result stands all the same,
	// and lost why one that ran has no record. active counts the calls that run something now, and since is when the run began (unsure.go).
	unsure map[string]map[string]*unsure
	sure   map[string]any
	lost   map[string][]string
	active int
	since  time.Time
	commit func() string
	shown  sync.Mutex
	// fails are how often the tests of each program failed in the last runs, and failing guards them (alone.go).
	fails   map[string]*fails
	failing sync.Mutex
}

// maker is a test of the package from that makes something which the tests of other packages, or the others of its own, copy, such as a
// database: what it ran counts for all of them. It has done so only where the declaration ran too. Else the thing was there already, and
// only a note of an earlier run says what made it (made.go).
type maker struct{ of, from, test, ran string }

// serves says whether the tests of a package copy what this one makes.
func (m maker) serves(path string) bool {
	if all, ok := strings.CutSuffix(m.of, "/..."); ok {
		return path == all || strings.HasPrefix(path, all+"/")
	}
	return path == m.of
}

// makerFor is the unit whose test makes what the tests of a package copy, and empty where they copy nothing.
func (p *plugin) makerFor(path string) string {
	for _, m := range p.makers {
		if m.serves(path) {
			return "maker " + p.options.analysis("").Name(m.from)
		}
	}
	return ""
}

// makerIn is the test of a package that makes something.
func (p *plugin) makerIn(path string) (maker, bool) {
	i := slices.IndexFunc(p.makers, func(m maker) bool { return m.from == path })
	if i < 0 {
		return maker{}, false
	}
	return p.makers[i], true
}

// The kinds of units.
const (
	aProgram = iota
	aGroup
	aMaker
	anUntested
)

// work is what a unit does. beside are the tests with which one that failed before has to pass in one process, itself among them, once it passes
// alone, and apart are those of them that run alone as well (alone.go). packages are those without tests (untested.go).
type work struct {
	kind                 int
	of                   listed
	tests, beside, apart []string
	packages             []string
}

func main() {
	// A run is short and its analysis makes much that is soon done with. Collecting that less often costs a third more memory and a sixth less
	// processor time.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(400)
	}
	// With that the heap may grow to five times what is in use. The plug-in shares the machine with the compiler and the linker, which build
	// beside it, and with the processes of the tests and what they start. So it takes a quarter of the memory that it may have, and collects
	// more often where its heap comes near that: on a machine of 16 GB that is 4 GB.
	if limit := memoryOf(); limit > 0 && os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(limit / 4)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
		os.Exit(1)
	}
}

// memoryOf is the memory that this program may have: the limit of its control group, where that is less than the machine has, or else all of
// the machine's. It is 0 where neither says.
func memoryOf() int64 {
	var all int64
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for line := range strings.Lines(string(data)) {
			if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
				if kb, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64); err == nil {
					all = kb << 10
				}
			}
		}
	}
	// Version 2 of control groups, then version 1, which says a very large number where there is no limit.
	for _, name := range []string{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"} {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		if limit, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); err == nil && limit > 0 && (all == 0 || limit < all) {
			return limit
		}
		break
	}
	return all
}

func run() error {
	processors := runtime.GOMAXPROCS(0)
	p := &plugin{
		say: &speaker{to: bufio.NewWriter(os.Stdout)}, began: time.Now(), targets: map[string]target{},
		binaries: map[string]func() (*binary, error){},
		left:     map[string]int{},
		gaps:     map[string]map[string]gap{}, ended: map[string]bool{},
		set: map[string][]variable{}, args: map[string][]string{}, fails: map[string]*fails{},
		unsure: map[string]map[string]*unsure{}, sure: map[string]any{}, lost: map[string][]string{}, since: time.Now(),
	}
	flag.StringVar(&p.options.tags, "tags", "", "comma-separated build tags")
	flag.BoolVar(&p.options.race, "race", false, "build with the race detector")
	flag.StringVar(&p.keep, "keep", ".incremental/gotests", "a directory that keeps the analysis of each package and its program")
	flag.StringVar(&p.says, "says", "", "a file for what changed behind each process since its run, as JSON, for a program that reads it")
	flag.IntVar(&p.size, "size", 10, "how many tests share a process, more or less")
	flag.IntVar(&p.parallel, "parallel", 4, "how many tests of a process that call t.Parallel run at the same time")
	flag.DurationVar(&p.time, "timeout", 10*time.Minute, "how long one process may take")
	at := flag.Int("p", 0, "how many processes of tests run at the same time. Without it as many as there are processors, as go test does with packages. A server that the tests share can want fewer")
	flag.Func("maker", "<packages>=[<package>:]<test>[,<declaration>]: a test that makes what those packages copy, such as a database, and what it runs only then. It is a test of the same package, where it names none. <packages> may end in /...", func(text string) error {
		of, rest, ok := strings.Cut(text, "=")
		if !ok {
			return errors.New("it names no test")
		}
		from, rest, other := strings.Cut(rest, ":")
		if !other {
			from, rest = of, from
		}
		test, ran, _ := strings.Cut(rest, ",")
		if m, ok := p.makerIn(from); ok && (m.test != test || m.ran != ran) {
			return fmt.Errorf("%s has the maker %s already", from, m.test)
		}
		p.makers = append(p.makers, maker{of, from, test, ran})
		return nil
	})
	flag.StringVar(&p.made, "made", "", "a command for sh that prints a line for each thing that a maker made and that is there now, such as each prepared database of a server. A thing that was made anew has to get another line, and no two things may ever have the same one. Without this flag nobody knows what made a thing that is there already, and then all tests that copy it run again after each change for which the maker runs again")
	flag.Func("bazel", "<package>=<label>: the target of Bazel whose result the tests of a package stand for, so that they run again too where Bazel builds or starts it in another way", p.targetFlag)
	bazelFlags := flag.String("bazel-flags", "", "the flags with which Bazel tests these targets, such as --config=ci")
	var bazelRunner *regexp.Regexp
	flag.Func("bazel-runner", "a regular expression for files of the repository that only the program around the tests reads and that say nothing about them, such as how long each may take", func(text string) (err error) {
		bazelRunner, err = regexp.Compile(text)
		return err
	})
	flag.Func("skip", "a regular expression for the tests that do not run, as with go test", func(text string) (err error) {
		p.skip, err = regexp.Compile(text)
		return err
	})
	flag.Func("set", "<package>=<name>=<value>: a variable for the tests of this package alone, such as where a program is that only they start. A value for PATH comes before the others. All tests of the package rest on the value, unless -where names the variable", p.setFlag)
	flag.Func("arg", "<package>=<argument>: an argument for the test program of this package alone, as go test -args gives it, such as -check where its tests know that flag. All tests of the package rest on it", func(text string) error {
		of, arg, ok := strings.Cut(text, "=")
		if !ok || of == "" || arg == "" || strings.HasPrefix(strings.TrimLeft(arg, "-"), "test.") {
			return errors.New("it is not <package>=<argument>, or the argument is one of package testing, which has an option here")
		}
		p.args[of] = append(p.args[of], arg)
		return nil
	})
	flag.Func("where", "comma-separated variables, and files outside of the project by their whole name, that only say where something is, such as a server or this machine (/etc/hosts in a container), so that another value or content starts nothing", func(text string) error {
		p.where = append(p.where, strings.Split(text, ",")...)
		return nil
	})
	flag.Func("shard", "<k>/<n>: only each n-th group of tests, from the k-th on, counted from 0", func(text string) error {
		if n, err := fmt.Sscanf(text, "%d/%d", &p.shard, &p.shards); n != 2 || err != nil || p.shard >= p.shards {
			return errors.New("it is no part such as 0/4")
		}
		return nil
	})
	only := flag.Bool("list", false, "print which tests share a process, a line for each, and run nothing")
	flag.Parse()
	if *at == 0 {
		*at = processors
	}
	if p.size < 1 || p.parallel < 1 || *at < 1 {
		return errors.New("-size, -parallel and -p take a number from 1 on")
	}
	p.processes, p.builds = make(chan struct{}, *at), make(chan struct{}, max(1, processors/4))
	if p.patterns = flag.Args(); len(p.patterns) == 0 {
		p.patterns = []string{"./..."}
	}
	var err error
	if p.root, err = os.Getwd(); err != nil {
		return err
	}
	if p.root, err = filepath.EvalSymlinks(p.root); err != nil {
		return err
	}
	if p.keep, err = filepath.Abs(p.keep); err != nil {
		return err
	}
	version, err := analysis.Version()
	if err != nil {
		return err
	}
	if !*only {
		if err := os.MkdirAll(filepath.Join(p.root, tables), 0o755); err != nil {
			return err
		}
	}
	// Where the input ends, the engine is gone, and the next one works in the same tree.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	p.commit = sync.OnceValue(func() string { return commitOf(ctx, p.root) })
	p.goRoot = sync.OnceValue(func() string {
		at, err := command(ctx, p.root, "go", "env", "GOROOT")
		if err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
		}
		return at
	})
	if p.says != "" {
		// What an earlier run said holds for nobody now.
		if err := os.Remove(p.says); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	p.askBazel(ctx, strings.Fields(*bazelFlags), bazelRunner)
	if *only {
		units, err := p.list(ctx)
		for _, u := range units {
			if w := p.units[u.Unit]; len(w.tests) > 0 {
				fmt.Println(u.Unit + ": " + membersOf(w))
			}
		}
		return err
	}
	if err := p.say.tell("plugin", map[string]any{"speaks": 3, "name": "gotests", "version": version[:min(16, len(version))], "takes": 64}); err != nil {
		return err
	}
	var running sync.WaitGroup
	err = requests(os.Stdin, func(r request) error {
		switch {
		case r.Answer != nil:
			answers, err := p.answer(ctx, r.Answer.Questions)
			if err != nil {
				return p.say.tell("failed", err.Error())
			}
			return p.say.tell("answers", answers)
		case r.Differs != nil:
			out := make([]any, len(r.Differs))
			for i, one := range r.Differs {
				var err error
				if out[i], err = differ(one.Then, one.Now); err != nil {
					fmt.Fprintln(os.Stderr, "gotests:", err)
					out[i] = nil
				}
			}
			return p.say.tell("differs", out)
		case r.Run != nil:
			p.mu.Lock()
			p.active++
			p.mu.Unlock()
			running.Go(func() {
				var units sync.WaitGroup
				for _, u := range r.Run.Units {
					units.Go(func() {
						if err := p.say.tell("ran", p.one(ctx, u.Unit)); err != nil {
							fmt.Fprintln(os.Stderr, "gotests:", err)
						}
					})
				}
				units.Wait()
				p.mu.Lock()
				p.active--
				idle := p.active == 0
				p.mu.Unlock()
				if idle {
					if err := p.noteLeft(); err != nil {
						fmt.Fprintln(os.Stderr, "gotests: the processes of which something is not known run again the next time:", err)
					}
				}
				if err := p.say.tell("done", r.Run.ID); err != nil {
					fmt.Fprintln(os.Stderr, "gotests:", err)
				}
			})
		}
		return nil
	})
	stop() // what still runs ends
	running.Wait()
	p.behinds.Wait()
	p.sayLeftOut()
	p.sayUnsure(os.Stderr)
	if err := p.sayBehind(os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "gotests: what changed behind the kept processes is not known:", err)
	}
	if p.says != "" {
		err = errors.Join(err, p.writeSaid(p.says))
	}
	return err
}

// The plug-in's own questions.
const (
	kindHeads   = "heads"
	kindMembers = "members"
	kindLimits  = "limits"
	kindStandIn = "stands in"
	kindSteps   = "bazel steps"
	kindData    = "bazel data"
	kindMade    = "made by"
	// What stands at a place in the project, and its rights; the times of a file there, and all its numbers; and whether -where names something.
	kindStands  = "stands"
	kindTimes   = "times"
	kindNumbers = "numbers"
	kindWhere   = "where"
	kindSystem  = "system"
	// Which names in a directory fit a pattern.
	kindFits = "fits"
	kindGo   = "go stands"
	kindSet  = "set for"
	// Whether the result of a process stands of which something is not known.
	kindUnsure = "unsure"
)

// own answers a question of the plug-in's own that rests on the tree.
func (p *plugin) own(ctx context.Context, q question) full {
	if q.of == kindStandIn {
		return p.standsIn(ctx, q.name)
	}
	return heads(p.root, q.name)
}

func (p *plugin) answer(ctx context.Context, questions []question) ([]any, error) {
	answers := make([]any, len(questions))
	for i, q := range questions {
		switch {
		case q.kind == "units" && q.of == "":
			units, err := p.list(ctx)
			if err != nil {
				return nil, err
			}
			answers[i] = full{Value: units}
		case q.kind == "asks":
			answers[i] = full{Value: asks{Asks: []question{}, Complete: "what a process uses shows only as it runs"}, Complete: true}
		case q.kind == "may_keep":
			answers[i] = full{Answer: "yes", Complete: true}
		case q.kind == "own" && (q.of == kindHeads || q.of == kindStandIn):
			answers[i] = p.own(ctx, q)
		case q.kind == "own" && q.of == kindMembers:
			p.mu.Lock()
			w, ok := p.units[q.name]
			p.mu.Unlock()
			if answers[i] = false; ok {
				answers[i] = membersOf(w)
			}
		case q.kind == "own" && q.of == kindUnsure:
			p.mu.Lock()
			if answers[i] = p.sure[q.name]; answers[i] == nil {
				answers[i] = false
			}
			p.mu.Unlock()
		case q.kind == "own" && q.of == kindLimits:
			answers[i] = p.limits()
		case q.kind == "own" && q.of == kindSet:
			answers[i] = p.setFor(q.name)
		case q.kind == "own" && (q.of == kindStands || q.of == kindTimes || q.of == kindNumbers || q.of == kindWhere || q.of == kindSystem || q.of == kindFits || q.of == kindGo):
			answers[i] = p.stands(q.of, q.name)
		case q.kind == "own" && q.of == kindMade:
			if by, err := p.madeAnswer(ctx, q.name); err != nil {
				fmt.Fprintln(os.Stderr, "gotests:", err)
			} else {
				answers[i] = by
			}
		case q.kind == "own" && (q.of == kindSteps || q.of == kindData):
			answers[i] = p.bazelSays(q.of, q.name)
		}
	}
	return answers, nil
}

func membersOf(w work) string {
	if w.kind == anUntested {
		return strings.Join(w.packages, " ")
	}
	says := strings.Join(w.tests, " ")
	if len(w.beside) > 0 {
		says += " alone, and then " + strings.Join(w.beside, " ")
	}
	return says
}

// variable is one that the tests of a package get by -set.
type variable struct{ name, value string }

// setFlag takes a value of -set.
func (p *plugin) setFlag(text string) error {
	of, rest, _ := strings.Cut(text, "=")
	name, value, ok := strings.Cut(rest, "=")
	switch {
	case !ok || of == "" || name == "":
		return errors.New("it is not <package>=<name>=<value>")
	case name == "TMPDIR" || name == "PWD" || name == flags.DirVariable:
		return fmt.Errorf("each process gets a %s of its own", name)
	case slices.ContainsFunc(p.set[of], func(one variable) bool { return one.name == name }):
		return fmt.Errorf("%s has a %s already", of, name)
	}
	p.set[of] = append(p.set[of], variable{name, value})
	return nil
}

// setFor says what -set and -arg give the tests of a package, but for what only says where something is, and false where that is nothing.
func (p *plugin) setFor(path string) any {
	var says []string
	for _, one := range p.set[path] {
		if slices.Contains(p.where, one.name) {
			says = append(says, one.name+" is left out")
		} else {
			says = append(says, one.name+"="+one.value)
		}
	}
	slices.Sort(says)
	// The order of the arguments counts.
	for _, arg := range p.args[path] {
		says = append(says, "the argument "+arg)
	}
	if len(says) == 0 {
		return false
	}
	return strings.Join(says, "\n")
}

// limits is what the plug-in's own options change for a test.
func (p *plugin) limits() string { return fmt.Sprintf("%v, %d beside each other", p.time, p.parallel) }

// list gives the units as the test files are now.
func (p *plugin) list(ctx context.Context) ([]unit, error) {
	all, untested, err := listAll(ctx, p.root, p.options, p.patterns)
	if err != nil {
		return nil, err
	}
	for _, m := range p.makers {
		if !slices.ContainsFunc(all, func(of listed) bool { return of.Path == m.from }) && slices.ContainsFunc(all, func(of listed) bool { return m.serves(of.Path) }) {
			return nil, fmt.Errorf("%s is not among the packages of this run, and its test %s is to run first", m.from, m.test)
		}
	}
	units, found := []unit{}, map[string]work{}
	add := func(u unit, w work) {
		u.Asker = w.of.Name
		units, found[u.Unit] = append(units, u), w
	}
	for _, of := range all {
		made := "program " + of.Name
		code := []question{{"output", made, "code"}}
		add(unit{Unit: made}, work{kind: aProgram, of: of})
		makes, isMaker := p.makerIn(of.Path)
		if isMaker {
			if of.broken == "" && !slices.Contains(of.Tests, makes.test) {
				return nil, fmt.Errorf("%s has no test %s, which is to run first", of.Path, makes.test)
			}
			add(unit{Unit: "maker " + of.Name, Needs: []string{made}, Sees: code}, work{kind: aMaker, of: of, tests: []string{makes.test}})
		}
		if of.broken != "" {
			continue
		}
		tests, needs := of.Tests, []string{made}
		if isMaker {
			tests = slices.DeleteFunc(slices.Clone(tests), func(t string) bool { return t == makes.test })
		}
		if first := p.makerFor(of.Path); first != "" {
			needs = append(needs, first)
		}
		if p.skip != nil {
			tests = slices.DeleteFunc(slices.Clone(tests), p.skip.MatchString)
		}
		for _, group := range groups.Cut(tests, p.size) {
			if p.shards > 0 && numberOf(group[0])/16%p.shards != p.shard {
				continue
			}
			together, alone := p.part(of.Name, group)
			if len(together) > 0 {
				add(unit{Unit: of.Name + " " + group[0], Needs: needs, Sees: code}, work{kind: aGroup, of: of, tests: together})
			}
			for _, test := range alone {
				w := work{kind: aGroup, of: of, tests: []string{test}}
				if len(group) > 1 {
					w.beside, w.apart = group, alone
				}
				add(unit{Unit: of.Name + " " + test + " alone", Needs: needs, Sees: code}, w)
			}
		}
	}
	if len(untested) > 0 && p.shard == 0 {
		add(unit{Unit: unitUntested}, work{kind: anUntested, packages: untested})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// The engine asks for the list again in each round where it watches the tree. While something runs the places say what that does there.
	if p.active == 0 {
		if p.units != nil {
			p.since = time.Now()
		}
		p.readUnsure(found)
	}
	p.units = found
	return units, nil
}

// one does the work of a unit. What goes wrong with it is its end, and the others go on.
func (p *plugin) one(ctx context.Context, name string) ran {
	began := time.Now()
	p.mu.Lock()
	w, ok := p.units[name]
	p.ended[name] = true
	p.mu.Unlock()
	r := ran{Unit: name, Ended: "done", Complete: true, ObservedBy: "plug-in"}
	err := errors.New("there is no such unit in the newest list")
	if ok {
		switch w.kind {
		case aProgram:
			err = p.runProgram(ctx, w, &r)
		case anUntested:
			err = p.runUntested(ctx, w, &r)
		default:
			err = p.runTests(ctx, w, &r)
		}
	}
	if err != nil {
		r.Ended, r.Complete = "failed", "it did not end well"
		r.Word, _, _ = strings.Cut(err.Error(), "\n")
		if !errors.Is(err, errUnbuilt) {
			p.show(name, err.Error())
		}
	}
	r.TookMS = time.Since(began).Milliseconds()
	return r
}

// show writes what somebody wants to read of a failure, in one piece.
func (p *plugin) show(of, text string) {
	p.shown.Lock()
	defer p.shown.Unlock()
	fmt.Fprintf(os.Stderr, "--- %s\n%s\n", of, strings.TrimRight(text, "\n"))
}

// The output of a program's unit is its table of keys, and that of a maker's what it ran.
const (
	outCode = "code"
	outRan  = "ran"
)

// runProgram builds the program and says what it is made of. It builds also where no test will run: only the built file shows that an edit
// changed nothing in it.
func (p *plugin) runProgram(ctx context.Context, w work, r *ran) error {
	if w.of.broken != "" {
		return errors.New(w.of.broken + "\n" + setupFailed)
	}
	b, err := p.binary(ctx, w.of, true)
	if err != nil {
		return err
	}
	a := b.program
	// Only behind reads the analysis now.
	source := a.source
	a.source = nil
	of := map[string][]string{}
	p.mu.Lock()
	for unit, other := range p.units {
		if other.of.Name == w.of.Name && len(other.tests) > 0 {
			of[unit] = other.tests
		}
	}
	p.mu.Unlock()
	p.behinds.Go(func() {
		if err := p.behind(a, source, w.of.Name, of); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
		}
	})
	r.Asked, r.Complete = a.rests, a.complete
	if b.doubt != "" {
		r.Complete = b.doubt
	}
	at, err := p.writeTable(w.of.Name, table(a.code, b.content))
	if err != nil {
		return err
	}
	r.Outputs = map[string]output{outCode: {"path": at}}
	return nil
}

// tables is a directory below the root. It is there before the engine looks at anything, because the root can be the directory of a
// package, and then a new name in it is a change.
var tables = filepath.Join(".incremental", "gotests", "tables")

// writeTable gives the place of a program's table of keys, from the root. It is a file, because the engine hands out the text of an
// answer itself where that is all that it has, and each record of a process would hold the table.
func (p *plugin) writeTable(name, text string) (string, error) {
	at := filepath.Join(tables, digest(name)[:16])
	whole := filepath.Join(p.root, at)
	if err := replace(whole, []byte(text)); err != nil {
		return "", err
	}
	return at, waitPast(whole)
}

// waitPast returns once the clock of a file's file system has moved past the file's last change, as the engine asks for before it hears of
// an output: with the same time it could not tell a later write from this one.
func waitPast(file string) error {
	was, err := changed(file)
	if err != nil {
		return err
	}
	clock := file + ".clock"
	defer func() { _ = os.Remove(clock) }()
	for {
		if err := os.WriteFile(clock, []byte("tick"), 0o644); err != nil {
			return err
		}
		if now, err := changed(clock); err != nil || now.After(was) {
			return err
		}
		time.Sleep(time.Millisecond)
	}
}

// binary gives the built program of a package, and builds it where it is not there yet. anew builds it again, for the program's own unit, which
// alone keeps the analysis for behind: the units of its tests that ask after that share this build.
func (p *plugin) binary(ctx context.Context, of listed, anew bool) (*binary, error) {
	p.mu.Lock()
	get := p.binaries[of.Name]
	if get == nil || anew {
		get = sync.OnceValues(func() (*binary, error) {
			p.builds <- struct{}{}
			defer func() { <-p.builds }()
			return p.build(ctx, of, anew)
		})
		p.binaries[of.Name] = get
	}
	p.mu.Unlock()
	return get()
}

func command(ctx context.Context, dir, name string, args ...string) (string, error) {
	return commandWith(ctx, nil, dir, name, args...)
}

// commandWith gives the command these variables too.
func commandWith(ctx context.Context, env []string, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	endsWithAll(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s%s", name, args[0], err, out, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// endsWithAll gives a program a process group of its own, so that what it started ends with it.
func endsWithAll(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

func digest(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}
