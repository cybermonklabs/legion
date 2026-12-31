package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Of a run that nobody records nothing is kept. It only shows how its tests end. So it needs no analysis, and it takes the binaries of go
// test itself: one go command builds and links all packages that wait at the moment, with go's own order and go's own flags for the
// linker. With -exec it starts this program in place of each test binary. That one says where the binary is, and waits until the plug-in
// has run the tests that the engine asked for. So go starts as much beside each other as under go test, and takes each binary away
// itself.

// notRecorded is why no result of such a run is kept. The engine then does not count it as one of the last runs of a test either, so an
// earlier recorded result holds again once an edit is taken back.
const notRecorded = "nobody recorded it"

// errNotBuilt is why each test of a package fails that go test does not build. What the compiler said is on the standard error.
var errNotBuilt = errors.New("its package does not build")

const (
	// quiet is how long nobody may ask for a further package before a go command begins with those that wait. The engine asks for all that
	// have to run in a row.
	quiet = 30 * time.Millisecond
	// commands is how many go commands build at the same time. Those that do not know of each other can compile one package twice.
	commands = 4
	// manyRuns is more run requests than any project has packages: nothing here is held for a request but a place in a list.
	manyRuns = 1 << 20
)

// plains builds the packages of a run that nobody records.
type plains struct {
	ctx  context.Context
	root string
	args []string
	// packages is how many packages run at the same time.
	packages int
	// early holds a place for each binary that is built before a test asks for it, until nobody needs it.
	early chan struct{}

	mu      sync.Mutex
	all     map[string]*plain
	waiting []*plain
	// asked is when the newest of those came.
	asked     time.Time
	gathering bool
	building  int
	running   sync.WaitGroup
}

// plain is a package that is built, from the moment that somebody asks for it until nobody needs its binary.
type plain struct {
	listed
	// began is when the go command that builds it began. It read no source before that.
	began time.Time
	// users are the run requests that need it. One that was begun early can have none.
	users int
	early bool
	ready chan struct{}
	// These are there once it is ready. leave says that nobody needs the binary any more.
	binary string
	err    error
	leave  func()
	came   sync.Once
}

func newPlains(ctx context.Context, root string, f flags, packages, early int) *plains {
	return &plains{ctx: ctx, root: root, args: f.args(), packages: packages, early: make(chan struct{}, early), all: map[string]*plain{}}
}

// begin builds a package before a test asks for it. It gives nil where as many as there is room for wait for their tests already.
func (s *plains) begin(of listed) *plain {
	s.mu.Lock()
	defer s.mu.Unlock()
	if one := s.all[of.Dir]; one != nil {
		return one
	}
	select {
	case s.early <- struct{}{}:
		one := s.add(of)
		one.early = true
		return one
	default:
		return nil
	}
}

// take asks for a package, and gives what says that this request needs it no more. fits says whether a build that began at that time is
// good enough.
func (s *plains) take(of listed, fits func(began time.Time) bool) (one *plain, done func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	one = s.all[of.Dir]
	// One that somebody needs already began after it was asked for.
	if one != nil && one.users == 0 && !one.began.IsZero() && !fits(one.began) {
		s.running.Go(func() { s.drop(one) })
		one = nil
	}
	if one == nil {
		one = s.add(of)
	}
	one.users++
	return one, func() {
		s.mu.Lock()
		one.users--
		over := one.users == 0
		if over && s.all[of.Dir] == one {
			delete(s.all, of.Dir)
		}
		s.mu.Unlock()
		if over {
			s.drop(one)
		}
	}
}

// drop takes a package away that nobody needs.
func (s *plains) drop(one *plain) {
	<-one.ready
	one.leave()
	if one.early {
		<-s.early
	}
}

func (s *plains) add(of listed) *plain {
	one := &plain{listed: of, ready: make(chan struct{}), leave: func() {}}
	s.all[of.Dir] = one
	s.waiting, s.asked = append(s.waiting, one), time.Now()
	s.gather()
	return one
}

// gather begins a go command for all that wait, once nobody asks for more. The caller holds the lock.
func (s *plains) gather() {
	if s.gathering || len(s.waiting) == 0 || s.building == commands {
		return
	}
	s.gathering = true
	s.running.Go(func() {
		s.mu.Lock()
		for {
			rest := time.Until(s.asked.Add(quiet))
			if rest <= 0 {
				break
			}
			s.mu.Unlock()
			time.Sleep(rest)
			s.mu.Lock()
		}
		these := s.waiting
		s.waiting, s.gathering = nil, false
		s.building++
		began := time.Now()
		for _, one := range these {
			one.began = began
		}
		s.mu.Unlock()
		err := s.build(these)
		for _, one := range these {
			one.comes("", err, func() {})
		}
	})
}

// comes says that a package is built, or that it can't be. Only the first word counts.
func (one *plain) comes(binary string, err error, leave func()) (is bool) {
	one.came.Do(func() {
		one.binary, one.err, one.leave, is = binary, err, leave, true
		close(one.ready)
	})
	return is
}

// build runs one go command for these packages. Each is ready as soon as go has linked it, and the command ends when nobody needs any of
// them. The error is why the rest did not come.
func (s *plains) build(these []*plain) error {
	left := len(these)
	over := sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.building--
		s.gather()
	})
	defer over()
	at, leave, err := claim([]string{"plain", s.root, these[0].Dir})
	if err != nil {
		return err
	}
	defer leave()
	// Nobody else may say where a binary is. And go works in here, so that nothing of it is left where it was interrupted.
	work := filepath.Join(string(at), "work")
	if err := errors.Join(os.Mkdir(string(at), 0o700), os.Mkdir(work, 0o700)); err != nil {
		return err
	}
	from, err := listen(string(at))
	if err != nil {
		return err
	}
	defer from.Close()
	of := map[string]*plain{}
	for _, one := range these {
		of[one.Dir] = one
	}
	comes := func(one *plain, binary string, err error, leave func()) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		is := one.comes(binary, err, leave)
		if is {
			if left--; left == 0 {
				go over()
			}
		}
		return is
	}
	go func() {
		for {
			with, err := from.Accept()
			if err != nil {
				return
			}
			go s.hears(with, of, comes)
		}
	}()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := slices.Concat([]string{"test", "-json", "-vet=off", "-count=1", "-timeout=0", "-p=" + strconv.Itoa(s.packages), "-exec=" + quoted(self) + " handed " + quoted(string(at))}, s.args)
	paths := make([]string, len(these))
	for i, one := range these {
		paths[i] = one.Path
	}
	fmt.Fprintf(os.Stderr, "gotests: one go command builds %d packages\n", len(these))
	cmd := exec.CommandContext(s.ctx, "go", append(args, paths...)...)
	cmd.Dir, cmd.SysProcAttr, cmd.Env = s.root, endWithUs(), append(os.Environ(), "GOTMPDIR="+work)
	// An interrupt lets it wait for the compilers that it started.
	cmd.Cancel, cmd.WaitDelay = func() error { return cmd.Process.Signal(os.Interrupt) }, 5*time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	s.reads(out, these, comes)
	err = cmd.Wait()
	// Where a package is not built, go ends with a failure, and so it does where nothing was asked of a binary.
	return fmt.Errorf("go test: %w\n%s", cmp.Or(err, errors.New("it said no more")), stderr.String())
}

// reads takes what the go command says. A package that it can't build comes to no test, and only here one hears of it.
func (s *plains) reads(out io.Reader, these []*plain, comes func(*plain, string, error, func()) bool) {
	of, said := map[string]*plain{}, map[string]*strings.Builder{}
	for _, one := range these {
		of[one.Path] = one
	}
	for lines := bufio.NewReader(out); ; {
		line, err := lines.ReadString('\n')
		var event struct{ Action, Package, ImportPath, Output, FailedBuild string }
		switch bad := json.Unmarshal([]byte(line), &event); {
		case bad != nil && strings.TrimSpace(line) != "":
			fmt.Fprint(os.Stderr, line)
		case event.Action == "build-output" || event.Action == "output":
			name := cmp.Or(event.ImportPath, event.Package)
			if said[name] == nil {
				said[name] = &strings.Builder{}
			}
			said[name].WriteString(event.Output)
		case event.Action == "fail" && of[event.Package] != nil:
			text := ""
			// They are the same where go could not even begin to build it.
			for _, name := range slices.Compact([]string{event.FailedBuild, event.Package}) {
				if said[name] != nil {
					text += said[name].String()
				}
			}
			if comes(of[event.Package], "", errNotBuilt, func() {}) {
				fmt.Fprint(os.Stderr, text)
			}
		}
		if err != nil {
			return
		}
	}
}

// close ends what still runs, once nobody asks for anything more.
func (s *plains) close() {
	s.mu.Lock()
	for _, one := range s.all {
		if one.users == 0 {
			s.running.Go(func() { s.drop(one) })
		}
	}
	s.mu.Unlock()
	s.running.Wait()
}

// arrived is what the program in place of a test binary says.
type arrived struct {
	Binary string `json:"binary"`
	Dir    string `json:"dir"`
}

// hears takes a binary that go has linked. Where no request needs it yet, go gets its place back: it runs only so many at once, and
// maybe nobody ever asks for this one.
func (s *plains) hears(with net.Conn, of map[string]*plain, comes func(*plain, string, error, func()) bool) {
	var said arrived
	if err := json.NewDecoder(with).Decode(&said); err != nil || of[said.Dir] == nil {
		_ = with.Close()
		return
	}
	one, leave := of[said.Dir], func() { _ = with.Close() }
	s.mu.Lock()
	needed := one.users > 0
	s.mu.Unlock()
	if !needed {
		binary, away, err := setAside(said)
		leave()
		if !comes(one, binary, err, away) {
			away()
		}
		return
	}
	if !comes(one, said.Binary, nil, leave) {
		leave()
	}
}

// setAside moves a binary to a directory of the plug-in.
func setAside(said arrived) (binary string, away func(), err error) {
	at, away, err := claim([]string{"early", said.Dir})
	if err != nil {
		return "", func() {}, err
	}
	if err := os.Mkdir(string(at), 0o755); err != nil {
		return "", away, err
	}
	binary = filepath.Join(string(at), filepath.Base(said.Binary))
	return binary, away, os.Rename(said.Binary, binary)
}

// handedOver is what this program does where go test starts it in place of a test binary:
//
//	gotests handed <directory> <binary> [<argument>...]
//
// It ends when the plug-in needs the binary no more, or is gone.
func handedOver(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: gotests handed <directory> <binary> [<argument>...]")
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	with, err := net.Dial("unix", door(args[0]))
	if err != nil {
		// The plug-in is gone.
		return nil
	}
	defer with.Close()
	if err := json.NewEncoder(with).Encode(arrived{Binary: args[1], Dir: dir}); err != nil {
		return nil
	}
	_, _ = io.Copy(io.Discard, with)
	return nil
}

// door is the name of the socket in this directory. A socket's name holds no more than 107 bytes, and that of a directory can be longer.
// So it goes by a descriptor, which stays open as long as this program.
func door(dir string) string {
	at, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return filepath.Join(dir, "door")
	}
	return fmt.Sprintf("/proc/self/fd/%d/door", at)
}

func listen(dir string) (*net.UnixListener, error) {
	from, err := net.ListenUnix("unix", &net.UnixAddr{Name: door(dir), Net: "unix"})
	if err == nil {
		// The directory goes with it.
		from.SetUnlinkOnClose(false)
	}
	return from, err
}

// quoted is a word of -exec, as the go command splits it.
func quoted(word string) string {
	if !strings.ContainsAny(word, " \t\n'\"") {
		return word
	}
	if !strings.Contains(word, "'") {
		return "'" + word + "'"
	}
	return `"` + word + `"`
}

// runPlain runs these tests of a package without an analysis of it, and says how they ended.
func (p *plugin) runPlain(ctx context.Context, name string, tests []string) error {
	set, err := p.settings()
	if err != nil {
		return err
	}
	of, err := p.find(ctx, name)
	if err != nil {
		return err
	}
	p.mu.Lock()
	b := p.last[name]
	p.mu.Unlock()
	// A build that began before the engine decided can have read a file before an edit, and the analysis the same one after it.
	one, done := p.plains.take(of, func(began time.Time) bool { return b != nil && b.isOlderThan(began) })
	defer done()
	<-one.ready
	unitOf := func(test string) string { return unitName(name, test) }
	if errors.Is(one.err, errNotBuilt) {
		ends := map[string]ran{}
		for _, test := range tests {
			ends[test] = ran{Ended: "failed", Word: one.err.Error()}
		}
		return sayEnds(p.say, tests, ends, unitOf)
	} else if one.err != nil {
		return one.err
	}
	p.places <- struct{}{}
	defer func() { <-p.places }()
	r := &runner{binary: one.binary, dir: of.Dir, programs: programsOf(set), limits: p.limits, plain: true, to: os.Stderr, unitOf: unitOf}
	// They share a process, as under go test, and what they make once for all of them is made once.
	return r.inTurn(ctx, []stage{{batches: sized(tests)}}, p.turnOf(name), func(_ int, one process) error {
		return sayEnds(p.say, one.asked, one.ends(), unitOf)
	})
}

// sayEnds reports tests that ran without a record, and those that did not run.
func sayEnds(to *speaker, tests []string, ends map[string]ran, unitOf func(test string) string) error {
	for _, test := range tests {
		r := ends[test]
		r.Unit = unitOf(test)
		if r.Complete == nil {
			r.Complete = notRecorded
		}
		if err := to.tell("ran", r); err != nil {
			return err
		}
	}
	return nil
}
