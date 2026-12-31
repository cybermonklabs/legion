// Command gotests is the engine's plug-in for Go tests (tools/incremental/engine). A unit is one top-level
// test, fuzz target or example of a package, named by the package's import path and its own name.
//
//	incremental-engine run --watch --accept plug-in --accept "host: terminal" --give HOME ... --store <dir> --
//		gotests -rewrite <program> [-tags <list>] [-race] [-keep <dir>] [-p <n>] [-timeout <duration>] [-parallel <n>] [-together] [<package>...]
//
// It asks nothing of the project but that go test works in it. The engine watches, and so it knows what each test used:
// each test process marks its begin and its end (marked.go). The plug-in answers for the one thing that no recorder sees,
// which is what the test binary is made of. Where nobody watches, no test has a record and each runs every time.
//
// The plug-in and the tests get PATH and the variables that --give names, and no other. The go command needs HOME, or
// GOCACHE and GOMODCACHE, and each GO variable that is set. prepared.go is the form for a place without the go command.
//
// The tests of a package run in the order of go test: those that do not call t.Parallel one after the other, with none of the
// package beside them, and then those that do, up to -parallel at the same time (order.go). Up to -p packages run beside each
// other, and no more than the engine's --jobs where somebody gives that. Where nobody records, go test itself gives out the
// packages, up to -p (plain.go).
//
// No test sees whether the person has a terminal: both of its outputs are one pipe, as under go test. The engine notes for each
// test whether there is one, unless it is told to accept that. Without the word, what ran in a Job runs again at a terminal.
//
// Each test of a recorded run has a process of its own, so its result is that of the test alone, and nothing that another
// test did is behind it. Where nobody records, nothing is kept, and the tests of a package share a process as under go test.
// In one process with others a test can find what they left: a variable, a value that the
// standard library keeps, a file, the environment. -together runs the tests of a package in one process, and says
// that somebody has shown that none of them changes the result of another one.
//
// The test binary is built from a rewritten copy of the project and on a changed copy of the Go runtime. The first notes
// which declarations a test ran, and the second what a test asked the runtime about the program or the machine, such as the
// line of a call or the number of processors (asked.go). Only the runtime of a version of Go that this program knows is
// changed. With another one each test runs each time, and the engine says why.
//
// The result is that of go test -json, so testing.Verbose() is true. It is that of the test and not that of go vet,
// which go test runs first. Three things that a test can see are in no record. The lines that the testing package puts before
// its messages move with the source; a test sees them only where it takes over the output of its own process. A program that
// reads the machine code of a module's own assembly sees other addresses. And one that asks for the rights or the time
// of a file is kept when only those change: the engine asks for the content, and for whether it may be executed.
package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

type plugin struct {
	root     string
	rewriter string
	keep     string
	patterns []string
	flags    flags
	limits   limits
	together bool
	say      *speaker
	facts    facts
	proofs   proofs
	// begin starts each process of tests.
	begin   begin
	imports importedDirs
	// ready is the binary that somebody else built, or nil.
	ready *prepared

	// packages is how many packages run at the same time, and building holds a place for each that is built.
	packages int
	building chan struct{}
	// filled is over once a build has ended, so that the build cache holds what the packages have in common.
	filled sync.Once
	// analysing holds a place for each package that is analysed. The first of them goes alone, since it reads what the others have in
	// common.
	analysing chan struct{}
	alone     sync.Mutex
	common    bool

	// plains builds the packages where nobody records this run and the binary is not a prepared one, and else is nil (plain.go). Places
	// holds one for each of its packages that runs.
	plains *plains
	places chan struct{}
	// settings are those of the go command, which the plug-in asks for once.
	settings func() (map[string]string, error)

	mu sync.Mutex
	// listed are the packages of this run, as the go command listed them last.
	listed []listed
	// last is the newest analysis of each test binary, for as long as it holds, and looking is held while one of them is made.
	last    map[string]*analysed
	looking map[string]*sync.Mutex
	// summedAs is the last answer about each go.sum (sums.go).
	summedAs map[string]any
	runs     int
	// turns are of each test binary.
	turns map[string]*turn
	// built are the directories in which each test binary was built.
	built map[string][]*built
	// unbuilt has each test binary whose build failed.
	unbuilt map[string]unbuilt
	// ended has the binary that the tests of each run request ran from, which ended and which the engine has not taken yet.
	ended map[uint64]*built
}

// builders is how many packages are built at the same time until the first of them is built, whatever -p says. Each build is a go
// command of its own, which starts as many compilers as there are processors. Where the build cache is empty, all of them compile the
// same packages. After that a build is mostly one link, and mostBuilders of them run beside each other.
const builders = 4

func mostBuilders() int { return max(builders, runtime.GOMAXPROCS(0)/3) }

func main() {
	if len(os.Args) > 1 && os.Args[1] == "marked" {
		code, err := marked(os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
		}
		os.Exit(code)
	}
	if len(os.Args) > 1 && os.Args[1] == "parent" {
		if err := showParent(); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "handed" {
		if err := handedOver(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "prepare" {
		if err := prepare(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		return
	}
	outside := ""
	if len(os.Args) > 3 && os.Args[1] == "head" {
		// The engine gives the program outside no mark. What this program does where it is recorded, it does here as well.
		outside = os.Args[2]
		if err := os.Setenv(markVariable, os.Args[3]); err != nil {
			fmt.Fprintln(os.Stderr, "gotests:", err)
			os.Exit(1)
		}
		os.Args = append(os.Args[:1], os.Args[4:]...)
	}
	if err := run(outside); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
		os.Exit(1)
	}
}

// run is the plug-in. Where outside names a directory, it is only the head of one, whose hands are there (hands.go).
func run(outside string) error {
	p := &plugin{last: map[string]*analysed{}, looking: map[string]*sync.Mutex{}, say: &speaker{to: bufio.NewWriter(os.Stdout)}, facts: facts{at: map[fact]int{}}, begin: here}
	engine := io.Reader(os.Stdin)
	if outside != "" {
		at, err := meet(outside)
		if err != nil {
			return err
		}
		// Before anything else, since the hands wait for it.
		lines, err := at.call()
		if err != nil {
			return err
		}
		defer lines.Close()
		p.say.to, p.begin, engine = bufio.NewWriter(lines), at.there, lines
	}
	flag.StringVar(&p.rewriter, "rewrite", "", "the program of tools/incremental/gotests/reusego/rewrite")
	flag.StringVar(&p.flags.tags, "tags", "", "comma-separated build tags")
	flag.BoolVar(&p.flags.race, "race", false, "build with the race detector")
	flag.StringVar(&p.keep, "keep", "", "a directory that keeps the analysis of each package")
	flag.IntVar(&p.packages, "p", runtime.GOMAXPROCS(0), "how many packages run at the same time")
	flag.DurationVar(&p.limits.time, "timeout", 10*time.Minute, "how long one process may take")
	flag.IntVar(&p.limits.parallel, "parallel", runtime.GOMAXPROCS(0), "how many tests of a package that call t.Parallel run at the same time")
	flag.BoolVar(&p.together, "together", false, "run the tests of a package in one process, where somebody has shown that none changes the result of another")
	binary := flag.String("binary", "", "a test binary that gotests prepare built, and then each argument is one of its tests")
	file := flag.String("analysis", "", "the analysis that gotests prepare wrote with that binary")
	dir := flag.String("dir", ".", "the directory in which the tests of that binary run")
	flag.Parse()
	flag.Visit(func(f *flag.Flag) { p.limits.given = p.limits.given || f.Name == "parallel" })
	if p.limits.parallel < 1 {
		return errors.New("-parallel takes a number from 1 on")
	}
	if p.packages < 1 {
		return errors.New("-p takes a number from 1 on")
	}
	p.building = make(chan struct{}, min(p.packages, mostBuilders()))
	p.analysing = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for range cap(p.building) - builders {
		p.building <- struct{}{}
	}
	made, err := p.open(*binary, *file, *dir, flag.Args())
	if err != nil {
		return err
	}
	if p.root, err = os.Getwd(); err != nil {
		return err
	}
	if p.root, err = filepath.EvalSymlinks(p.root); err != nil {
		return err
	}
	if p.ready != nil {
		p.ready.analysed.dir = within(p.root, p.ready.dir)
	}
	// It is there before the engine asks about anything in it.
	if outside == "" {
		if err := clearLeft(); err != nil {
			return err
		}
	}
	// Where the input ends, the engine is gone, and the next one works in the same tree.
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	p.settings = sync.OnceValues(func() (map[string]string, error) {
		set, err := settingsOf(ctx, p.root)
		return set, errors.Join(err, givesToTests(set["GOFLAGS"]))
	})
	takes := p.packages
	marks, recorded := os.LookupEnv(markVariable)
	if !recorded && p.ready == nil {
		p.plains = newPlains(ctx, p.root, p.flags, p.packages, cap(p.building))
		p.places = make(chan struct{}, p.packages)
		defer p.plains.close()
		// The go command wants to know all packages at once, and says itself how many run beside each other.
		takes = manyRuns
	}
	// Each test gets PWD with its directory in it, and knowsPlace says which one read it.
	about := map[string]any{"speaks": 3, "name": "gotests", "version": made, "takes": takes, "taken": true, "hears": []string{"PWD"}}
	if outside == "" {
		if engine, err = p.begins(ctx, about, marks, recorded, engine); err != nil || engine == nil {
			return err
		}
	}
	var running sync.WaitGroup
	defer p.leaveBuilt()
	defer running.Wait()
	defer stop() // first of these, so that what still runs ends
	return requests(engine, func(r request) error {
		switch {
		case r.Answer != nil:
			if err := p.answer(ctx, r.Answer.Questions, r.Answer.Asker, r.Answer.Values); err != nil {
				return p.say.tell("failed", err.Error())
			}
		case r.Run != nil:
			units := make([]string, len(r.Run.Units))
			for i, u := range r.Run.Units {
				units[i] = u.Unit
			}
			running.Go(func() {
				at, err := p.run(ctx, units)
				if err != nil {
					err = p.say.tell("failed", err.Error())
				} else {
					err = p.end(r.Run.ID, at)
				}
				if err != nil {
					fmt.Fprintln(os.Stderr, "gotests:", err)
				}
			})
		case r.Taken != nil:
			p.took(*r.Taken)
		}
		return nil
	})
}

// begins says the first line of the plug-in. Where the run is recorded, it names a head outside, and where the engine has started that,
// this process is only the hands: once the run is over, it gives no engine. Else it gives what the engine says from then on.
func (p *plugin) begins(ctx context.Context, about map[string]any, marks string, recorded bool, engine io.Reader) (io.Reader, error) {
	// A prepared binary has its analysis with it, so there is nothing to do outside.
	if !recorded || p.ready != nil {
		return engine, p.say.tell("plugin", about)
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	at, leave, err := claim([]string{"outside", p.root})
	if err != nil {
		return nil, err
	}
	defer leave()
	if err := os.Mkdir(string(at), 0o700); err != nil {
		return nil, err
	}
	where, err := meet(string(at))
	if err != nil {
		return nil, err
	}
	defer where.dir.Close()
	listener, err := net.ListenUnix("unix", where.at)
	if err != nil {
		return nil, err
	}
	defer listener.Close()
	about["outside"] = append([]string{self, "head", string(at), marks}, os.Args[1:]...)
	if err := p.say.tell("plugin", about); err != nil {
		return nil, err
	}
	first := json.NewDecoder(engine)
	var said struct {
		Outside *bool `json:"outside"`
	}
	if err := first.Decode(&said); err != nil {
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return nil, err
	}
	if said.Outside == nil {
		return nil, errors.New("the engine did not say whether the program outside is there")
	}
	rest := io.MultiReader(first.Buffered(), engine)
	if !*said.Outside {
		return rest, nil
	}
	return nil, p.hands(ctx, listener, rest)
}

// open takes the packages, or the prepared binary, and gives the version of the plug-in for them.
func (p *plugin) open(binary, file, dir string, args []string) (made string, err error) {
	if binary != "" || file != "" {
		if p.ready, err = readPrepared(binary, file, dir, args); err != nil {
			return "", err
		}
		return maker(p.ready.Recorder, p.together)
	}
	if p.patterns = args; len(args) == 0 {
		p.patterns = []string{"./..."}
	}
	if p.rewriter == "" {
		return "", errors.New("-rewrite names no program")
	}
	if p.rewriter, err = filepath.Abs(p.rewriter); err != nil {
		return "", err
	}
	builder, err := recorder(p.rewriter)
	if err != nil {
		return "", err
	}
	return maker(builder, p.together)
}

// recorder names what builds a recorded binary: this program and the rewriter, by their content.
func recorder(rewriter string) (string, error) {
	program, err := analysis.Version()
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(rewriter)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%.16s %.16x", program, sha256.Sum256(data)), nil
}

// maker is the version of the plug-in for the engine, which keeps no record and no answer of another one. It
// changes with this program, with what built the recorded binary, and with whether tests share a process.
func maker(recorder string, together bool) (string, error) {
	program, err := analysis.Version()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\n%s\n%t", program, recorder, together))
	return hex.EncodeToString(sum[:8]), nil
}

// binary gives the analysis of the test binary of a name in the tree as it is now.
func (p *plugin) binary(ctx context.Context, name string) (*analysed, error) {
	if p.ready != nil {
		if name != p.ready.Name {
			return nil, fmt.Errorf("the prepared binary is %s, and not %s", p.ready.Name, name)
		}
		return p.ready.analysed, nil
	}
	p.mu.Lock()
	if p.looking[name] == nil {
		p.looking[name] = &sync.Mutex{}
	}
	looking := p.looking[name]
	p.mu.Unlock()
	looking.Lock()
	defer looking.Unlock()
	p.mu.Lock()
	b := p.last[name]
	p.mu.Unlock()
	if b != nil && b.holds(ctx, p.root) {
		return b, nil
	}
	// Where nobody records, the build begins together with the analysis: a test that has to run waits for both.
	var early *plain
	if p.plains != nil {
		of, err := p.find(ctx, name)
		if err != nil {
			return nil, err
		}
		early = p.plains.begin(of)
	}
	defer p.analyses()()
	b, err := analyse(ctx, p.root, name, p.keep, p.flags, early)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.last[name] = b
	p.mu.Unlock()
	return b, nil
}

// analyses waits until one more package may be analysed, and gives what says that it is.
func (p *plugin) analyses() (done func()) {
	p.alone.Lock()
	if !p.common {
		return func() {
			p.common = true
			p.alone.Unlock()
		}
	}
	p.alone.Unlock()
	p.analysing <- struct{}{}
	return func() { <-p.analysing }
}

// inPlace builds something once there is a place for one more build.
func (p *plugin) inPlace(build func() error) error {
	p.building <- struct{}{}
	err := build()
	<-p.building
	p.filled.Do(func() {
		for range cap(p.building) - builders {
			<-p.building
		}
	})
	return err
}

// run does the work of these units, which are tests of one package. It gives the directory with their binary, or nil where somebody
// else built it.
func (p *plugin) run(ctx context.Context, units []string) (*built, error) {
	of, _, _ := strings.Cut(units[0], " ")
	names := make([]string, len(units))
	for i, u := range units {
		names[i] = strings.TrimPrefix(u, of+" ")
	}
	if names[0] == setupFailed {
		one, err := p.find(ctx, of)
		if err != nil {
			return nil, err
		}
		return nil, p.notBuilt(ctx, of, names, nil, errors.New(one.broken))
	}
	if p.plains != nil {
		return nil, p.runPlain(ctx, of, names)
	}
	b, err := p.binary(ctx, of)
	if err != nil {
		return nil, err
	} else if why := p.whyNot(of, b); why != nil {
		return nil, p.notBuilt(ctx, of, names, b, why)
	}
	p.mu.Lock()
	p.runs++
	run := fmt.Sprint(of, " ", p.runs)
	p.mu.Unlock()
	if p.ready != nil {
		made, err := os.Lstat(p.ready.file)
		if err != nil {
			return nil, err
		}
		return nil, p.each(ctx, b, p.ready.file, made, p.ready.dir, run, "", names)
	}
	at, done, err := p.builtOf(b)
	if err != nil {
		return nil, err
	}
	defer done()
	// Not before builtOf, or the binary of this package could go and be built again, and not after the build, which needs the room.
	p.leaveTaken()
	if _, err := p.imports.look(p.root, p.keep, b.imported, time.Time{}); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
	}
	var began time.Time
	if !at.holds(b) {
		began = time.Now()
		if err := at.build(b, func(work string) (binary string, err error) {
			err = p.inPlace(func() (err error) {
				// It can have failed while this one waited for its place.
				if err := p.whyNot(of, b); err != nil {
					return err
				}
				binary, err = build(ctx, b, p.rewriter, p.root, work, p.flags)
				return err
			})
			return binary, err
		}); err != nil {
			return nil, p.notBuilt(ctx, of, names, b, err)
		}
	}
	// Where there is a newer analysis of the same binary, the build noted only here what the rewriter left without a mark.
	from := at.of
	changed, err := b.compiler.doubted(ctx, p.root, b.settings)
	if err != nil {
		return nil, err
	}
	if same, err := b.same(ctx, p.root, p.keep, p.flags, began); err != nil {
		return nil, err
	} else if !same {
		changed = "a file that the binary is built from can have changed while it was built"
	}
	if dir, err := p.imports.look(p.root, p.keep, from.imported, time.Now()); dir != "" || err != nil {
		changed = cmp.Or(changed, "Go's own tree or a module changed while the binary was built, or nobody can read it: "+cmp.Or(dir, fmt.Sprint(err)))
	}
	if changed != "" {
		at.of = nil
	} else {
		at.asked = true
	}
	return at, p.each(ctx, from, at.binary, at.made, from.place, run, changed, names)
}

// whyNot is why nobody can build what this analysis is of, where that is known. The tests of a package come in many requests, and one
// attempt is enough for all of them.
func (p *plugin) whyNot(of string, b *analysed) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if last := p.unbuilt[of]; last.of == b && last.why != nil {
		return last.why
	}
	return b.refused
}

// unbuilt is an analysis, or nil where there is none, and why its binary can't be built.
type unbuilt struct {
	of  *analysed
	why error
}

// notBuilt says of each of these tests that it failed, because nobody could build their package. The run goes on with the others, as
// under go test. What the go command said is on the standard error, once. Where the run is over, or where it is about one binary that
// somebody prepared, there are no others, and it gives the error back.
func (p *plugin) notBuilt(ctx context.Context, of string, tests []string, b *analysed, why error) error {
	if p.ready != nil || ctx.Err() != nil {
		return why
	}
	p.mu.Lock()
	last, is := p.unbuilt[of]
	if p.unbuilt == nil {
		p.unbuilt = map[string]unbuilt{}
	}
	p.unbuilt[of] = unbuilt{of: b, why: why}
	p.mu.Unlock()
	if !is || last.of != b {
		fmt.Fprintln(os.Stderr, "gotests:", why)
	}
	ends := map[string]ran{}
	for _, test := range tests {
		ends[test] = ran{Ended: "failed", Word: errNotBuilt.Error(), Complete: errNotBuilt.Error()}
	}
	return sayEnds(p.say, tests, ends, func(test string) string { return unitName(of, test) })
}

// end says that nothing more comes for a run request, whose tests ran from this binary.
func (p *plugin) end(id uint64, at *built) error {
	p.mu.Lock()
	if p.ended == nil {
		p.ended = map[uint64]*built{}
	}
	p.ended[id] = at
	p.mu.Unlock()
	return p.say.tell("done", id)
}

// took notes that the engine asks nothing any more about the tests of a run request.
func (p *plugin) took(id uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if at := p.ended[id]; at != nil {
		at.runs--
	}
	delete(p.ended, id)
}

// leaveTaken takes away each binary about which the engine asks nothing any more and from which no test runs now.
func (p *plugin) leaveTaken() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, all := range p.built {
		p.built[name] = slices.DeleteFunc(all, func(one *built) bool {
			if one.runs > 0 {
				return false
			}
			one.leave()
			return true
		})
	}
}

// built is a directory with a test binary. The engine asks about each file that a test used when it takes the end of that test, and
// that can be long after the plug-in has said it. So the directory stays until the engine has said of each run request whose tests ran
// from it that it needs nothing of them any more, and then until the next binary needs the room: another request can want the same
// one. A run of many packages has no room for all of their binaries.
//
// Its name is the same in each run, since the record of a test that uses its own binary holds it. So a later run of the
// same package takes the directory of an earlier one where the binary would be the same one.
type built struct {
	name  string
	at    home
	leave func()
	busy  bool
	// runs counts the run requests that took this directory and of which the engine did not say yet that it took their end.
	runs int
	// asked says that the engine can still ask about this binary, since a test that ran from it may be kept. Nothing is built here
	// again then.
	asked bool
	// of is what the binary was built from, or nil where that is not known, and made is the file as the build left it.
	of     *analysed
	binary string
	made   os.FileInfo
}

func (p *plugin) builtOf(b *analysed) (at *built, done func(), err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	all := p.built[b.Name]
	i := slices.IndexFunc(all, func(one *built) bool { return !one.busy && one.holds(b) })
	if i < 0 {
		i = slices.IndexFunc(all, func(one *built) bool { return !one.busy && !one.asked })
	}
	if i >= 0 {
		at = all[i]
	} else {
		at = &built{name: b.Name}
		if at.at, at.leave, err = claim([]string{"binary", b.Name}); err != nil {
			return nil, nil, err
		}
		if p.built == nil {
			p.built = map[string][]*built{}
		}
		p.built[b.Name] = append(all, at)
	}
	at.busy = true
	at.runs++
	return at, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		at.busy = false
	}, nil
}

func (p *plugin) leaveBuilt() {
	for _, all := range p.built {
		for _, one := range all {
			one.leave()
		}
	}
}

// holds says whether a build from b would give the binary that is here. A file or a directory that the analysis looked at can be
// another one since, with the same in it, and then there is a new analysis of the same binary.
func (o *built) holds(b *analysed) bool {
	if o.of == nil || o.of != b && (o.of.Bytes() != b.Bytes() || o.of.Paths != b.Paths || o.of.place != b.place) {
		return false
	}
	now, err := os.Lstat(o.binary)
	return err == nil && stampOf(now) == stampOf(o.made)
}

func (o *built) build(b *analysed, build func(work string) (binary string, err error)) error {
	o.of = nil
	if err := takeAway(string(o.at)); err != nil {
		return err
	}
	if err := os.Mkdir(string(o.at), 0o755); err != nil {
		return err
	}
	binary, err := build(string(o.at))
	if err != nil {
		return err
	}
	made, err := os.Lstat(binary)
	if err != nil {
		return err
	}
	o.of, o.binary, o.made = b, binary, made
	return nil
}

// each runs these tests of one binary, which was made as the file that made is of. A blind that is not empty says why none of them may
// be kept.
func (p *plugin) each(ctx context.Context, b *analysed, binary string, made os.FileInfo, dir, run, blind string, names []string) error {
	early, err := beforeGo(binary)
	if err != nil {
		return err
	}
	if early != "" {
		blind = cmp.Or(blind, early+" runs before Go does, and can read what no declaration stands for")
	}
	root, err := filepath.EvalSymlinks(p.root)
	if err != nil {
		return err
	}
	r := &runner{binary: binary, made: stampOf(made), dir: dir, named: b.dir, programs: b.programs(), limits: p.limits, holdsC: holdsC(b.Binary, p.flags.race), to: os.Stderr, unitOf: func(test string) string { return unitName(b.Name, test) }, begin: p.begin}
	_, recorded := os.LookupEnv(markVariable)
	return r.inTurn(ctx, stagesOf(b.Binary, names, p.together || !recorded), p.turnOf(b.Name), func(i int, one process) error {
		one.root, one.blind, one.foreign = root, cmp.Or(one.blind, blind), early != ""
		for _, dir := range b.imported {
			one.imported = append(one.imported, fact{own(kindImported, dir), p.imports.answer(dir)})
		}
		if one.started() {
			one.caches = cachesOf(b.settings, func(command string) bool { return p.proofs.looks(ctx, command, b.settings["GOROOT"], p.keep) })
		}
		return one.say(p.say, &p.facts, b, fmt.Sprintf("%s process %d", run, i), r.unitOf)
	})
}
