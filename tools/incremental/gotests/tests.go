package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/steps"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// binary is a built test program, whose functions say that they ran. Doubt says why it may be another one than the analysis read.
type binary struct {
	*program
	file   string
	tables *flags.Tables
	// content is the digest of the file (contentOf).
	content string
	doubt   string
	// comes says what the compiler made of the project's own code, from made where the go command left its files.
	comes groups.Comes
	made  *compiled.Program
}

// errUnbuilt is how the unit of a program ends that was not built. What the compiler said is shown before.
var errUnbuilt = errors.New("its program was not built")

// unbuilt is what the go command said of a program that it could not build.
type unbuilt struct{ error }

// build builds the program and says what it is made of. The two go side by side, because the go command needs nothing of what the analysis
// finds, and each of them keeps a processor or more busy for a good part of a run. The analysis stays for behind only where the program's own
// unit asked for the build: the plug-in keeps each built program while it lives, and the analysis of a large one takes hundreds of megabytes.
func (p *plugin) build(ctx context.Context, of listed, behind bool) (*binary, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var b *binary
	var failed error
	var compiling sync.WaitGroup
	a, err := p.analyse(ctx, of, func(source *analysis.Binary, settings map[string]string) {
		compiling.Go(func() { b, failed = p.compile(ctx, of, source, settings) })
	})
	if err != nil {
		stop()
	}
	compiling.Wait()
	if b != nil {
		// Nothing reads the compiler's files after the decision.
		defer b.made.Release()
	}
	if err = cmp.Or(err, failed); err != nil {
		if said := (unbuilt{}); errors.As(err, &said) {
			p.show("program "+of.Name, said.Error())
			err = errUnbuilt
		}
		return nil, err
	}
	b.program = a
	started, err := groups.Started(b.file)
	if err != nil {
		return nil, err
	}
	if a.code, err = groups.Of(a.source, started, b.comes); err != nil {
		return nil, err
	}
	if err := b.tables.Linked(b.file, a.code.Counters, a.code.Uncounted); err != nil {
		fmt.Fprintf(os.Stderr, "gotests: %s: each of its tests rests on the whole program: %v\n", of.Name, err)
	}
	// What counts of what the compiler made is in a.code now, and nothing reads the rest again.
	b.comes, b.made = nil, nil
	for _, one := range a.code.Unproven {
		fmt.Fprintf(os.Stderr, "gotests: %s: counts as changed, because the program does not have it as the compiler left it: %s\n", of.Name, one)
	}
	// The unit of the program can have been kept, and then its record is from the files as they were when the engine looked, which is
	// after this program began.
	b.doubt = changedSince(a.source, p.began)
	if !behind {
		a.source = nil
	}
	return b, nil
}

// compile builds the program. Its directory is the same each time, so the go command finds what it built there before.
func (p *plugin) compile(ctx context.Context, of listed, source *analysis.Binary, settings map[string]string) (*binary, error) {
	began := time.Now()
	at := filepath.Join(p.keep, "programs", digest(p.root, of.Name)[:16])
	out := filepath.Join(at, "flags")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	overlay, tables, err := flags.Write(out, source)
	if err != nil {
		return nil, err
	}
	b := &binary{file: filepath.Join(at, path.Base(of.Path)+".test"), tables: tables}
	version, err := analysis.Version()
	if err != nil {
		return nil, err
	}
	test := func(env []string, program string, more ...string) error {
		args := slices.Concat([]string{"test", "-c", "-vet=off", "-buildvcs=false", "-o", b.file}, more, p.options.args(), []string{of.Path})
		_, err := commandWith(ctx, env, p.root, program, args...)
		return err
	}
	program, env := tables.Go()
	env = append(slices.Clip(env), workspace(settings))
	if os.Getenv("GOGC") == "" {
		// The compiler and the linker collect half as often, which takes a tenth less processor time. Without what a debugger reads, they still need no more
		// memory than go test.
		env = append(slices.Clip(env), "GOGC=200")
	}
	for range 2 {
		work, err := os.MkdirTemp(os.Getenv("GOTMPDIR"), "gotests")
		if err != nil {
			return nil, err
		}
		defer func() { _ = os.RemoveAll(work) }()
		// go test leaves out what only a debugger reads, and go test -c does not. The names of the symbols stay, because one of them says what starts.
		if err := test(append(slices.Clip(env), "GOTMPDIR="+work), program, append(tables.Compile(settings["GOFLAGS"], p.root), "-overlay="+overlay, "-work")...); err != nil {
			// The copies with flags have other names and columns, so what somebody reads comes from a build of the files themselves.
			if plain := test([]string{workspace(settings)}, "go"); plain != nil {
				err = plain
			} else {
				err = fmt.Errorf("it compiles, and its copy with flags does not, which is a fault of this plug-in:\n%w", err)
			}
			return nil, unbuilt{err}
		}
		if b.content, err = contentOf(ctx, p.root, b.file); err != nil {
			return nil, err
		}
		made, err := compiled.Left(work, b.file, groups.Own(source))
		if err != nil {
			return nil, err
		}
		if b.comes = comes(filepath.Join(at, "compiled.json"), version+" "+b.content, made); b.comes != nil {
			b.made = made
			break
		}
		// The program is up to date, and nobody knows any more what the compiler made of it. So it is linked again.
		if err := os.Remove(b.file); err != nil {
			return nil, err
		}
	}
	if b.comes == nil {
		return nil, fmt.Errorf("the go command left nothing of what it linked into %s", b.file)
	}
	fmt.Fprintf(os.Stderr, "gotests: built %s in %.1f s\n", of.Name, time.Since(began).Seconds())
	return b, nil
}

// kept is what the compiler made of a built program, for the next time that the go command finds the program up to date. Of names the program, and
// the version of this plug-in, which can read the same files in another way.
type kept struct {
	Of   string         `json:"of"`
	Said *compiled.Said `json:"said"`
}

// comes gives what the compiler made of a program, from its own files or, where the go command left none, from the file at. It is nil where neither
// says it.
func comes(at, of string, made *compiled.Program) groups.Comes {
	if made == nil {
		var was kept
		if data, err := os.ReadFile(at); err != nil || json.Unmarshal(data, &was) != nil || was.Of != of || was.Said == nil {
			return nil
		}
		return func(compiled.Home) (*compiled.Said, error) { return was.Said, nil }
	}
	return func(home compiled.Home) (*compiled.Said, error) {
		said, err := made.Say(home)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(kept{of, said})
		if err != nil {
			return nil, err
		}
		return said, replace(at, data)
	}
}

// contentOf is what go test takes for the content of a built program: the last part of its build ID, which is a hash of the file without
// that ID. The ID names the sources too, so the bytes of two files can differ in it alone.
func contentOf(ctx context.Context, dir, file string) (string, error) {
	id, err := command(ctx, dir, "go", "tool", "buildid", file)
	if err != nil {
		return "", err
	}
	parts := strings.Split(id, "/")
	if last := parts[len(parts)-1]; len(parts) == 4 && len(last) == 20 {
		return last, nil
	}
	return "", fmt.Errorf("the program %s has the build ID %q, which says nothing of its content", file, id)
}

// process runs tests of a unit in one process and says what it used. passed and failed are empty where the process did not come to the end of its
// tests, as nobody can say then which of them was the reason.
func (p *plugin) process(ctx context.Context, w work, tests []string, r *ran) (passed, failed []string, err error) {
	b, err := p.binary(ctx, w.of, false)
	if err != nil {
		return nil, nil, err
	}
	p.processes <- struct{}{}
	defer func() { <-p.processes }()
	// Both have short names, because the path of a socket may not be long.
	temp, err := os.MkdirTemp("", "gt")
	if err != nil {
		return nil, nil, err
	}
	defer removeAll(temp)
	said, err := os.MkdirTemp("", "gr")
	if err != nil {
		return nil, nil, err
	}
	defer removeAll(said)
	if err := flags.Ready(said); err != nil {
		return nil, nil, err
	}
	quoted := make([]string, len(tests))
	for i, name := range tests {
		quoted[i] = regexp.QuoteMeta(name)
	}
	pattern := "^(" + strings.Join(quoted, "|") + ")$"
	if len(quoted) == 0 {
		pattern = "^$"
	}
	// The program ends itself after its time and says where each goroutine was. This one ends it where it does not.
	limited, stop := context.WithTimeout(ctx, p.time+time.Minute)
	defer stop()
	// go test gives -test.paniconexit0 as well, so that a test that ends the process with 0 fails.
	cmd := exec.CommandContext(limited, b.file, append([]string{"-test.paniconexit0", "-test.v=test2json", "-test.count=1", "-test.run=" + pattern,
		"-test.timeout=" + p.time.String(), "-test.parallel=" + strconv.Itoa(p.parallel)}, p.args[w.of.Path]...)...)
	endsWithAll(cmd)
	cmd.Dir = b.dir
	// As with go test, a program that a test left running may hold the output for a while (testWaitDelay in cmd/go/internal/test).
	cmd.WaitDelay = max(5*time.Second, p.time/10)
	programs := filepath.Join(b.settings["GOROOT"], "bin")
	path := programs + string(filepath.ListSeparator) + os.Getenv("PATH")
	cmd.Env = os.Environ()
	for _, one := range p.set[w.of.Path] {
		if one.name == "PATH" {
			path = one.value + string(filepath.ListSeparator) + path
		} else {
			cmd.Env = append(cmd.Env, one.name+"="+one.value)
		}
	}
	cmd.Env = append(cmd.Env, "TMPDIR="+temp, "PWD="+b.dir, "PATH="+path, flags.DirVariable+"="+said)
	// The output is read as it comes, and of what the tests print only the begin and the end are held: one that prints without an end would fill the
	// memory of the machine.
	var outcomes map[string]outcome
	var verdict string
	var shown ends
	out, in := io.Pipe()
	cmd.Stdout, cmd.Stderr = in, in
	var reading sync.WaitGroup
	reading.Go(func() { outcomes, verdict = read(out, &shown, func() {}) })
	var before look
	if _, makes := p.makerIn(w.of.Path); makes && p.made != "" {
		before = p.things(ctx)
	}
	ended := cmd.Run()
	_ = in.Close()
	reading.Wait()
	skipped := 0
	var started []string
	var bad []string
	for _, test := range tests {
		if outcomes[test].started {
			started = append(started, test)
		}
		switch outcomes[test].word {
		case "pass":
			passed = append(passed, test)
		case "skip":
			skipped++
			passed = append(passed, test)
		case "":
			// A TestMain can set -test.skip, such as for tests that only another test starts, each in a process of its own. go test leaves them out too.
			if verdict == allPassed {
				continue
			}
			bad = append(bad, test+": it did not start")
		default:
			failed = append(failed, test)
			bad = append(bad, test+": "+outcomes[test].word)
		}
	}
	if ended != nil {
		bad = append(bad, "the process ended with "+ended.Error())
	}
	if len(bad) > 0 {
		if verdict != someFailed {
			passed, failed = nil, nil
		}
		return passed, failed, fmt.Errorf("%s\n%s", strings.Join(bad, ", "), shown.String())
	}
	var words []string
	if skipped > 0 {
		words = append(words, fmt.Sprintf("%d of %d skipped", skipped, len(tests)))
	}
	if left := len(tests) - len(started); left > 0 {
		words = append(words, fmt.Sprintf("%d of %d not started, because the program leaves them out", left, len(tests)))
	}
	if len(words) > 0 {
		r.Outputs = map[string]output{"word": {"text": strings.Join(words, ", ")}}
	}
	return passed, failed, p.record(ctx, b, w, tests, started, r, said, temp, before)
}

// record says what a process used that ended well, which it left in the directory said. What it ran is in its keys. Where nobody can say all
// that it used, as where it started another program, it rests on the built program as a whole, as each result of go test does. tests are those
// that the process was to run, and started those that the program did not leave out: why it did so is in its TestMain and in what that reads,
// which count for each process. before is what makers had made when it began.
func (p *plugin) record(ctx context.Context, b *binary, w work, tests, started []string, r *ran, said, temp string, before look) error {
	name := w.of.Name
	r.Asked = []any{fact{own(kindLimits, ""), p.limits()}, fact{own(kindSet, w.of.Path), p.setFor(w.of.Path)}}
	if w.kind == aGroup {
		r.Asked = append(r.Asked, fact{own(kindMembers, r.Unit), membersOf(w)})
		if first := p.makerFor(w.of.Path); first != "" {
			r.Asked = append(r.Asked, question{"output", first, outRan})
		}
	}
	if b.doubt != "" {
		r.Complete = b.doubt
		return nil
	}
	t, hasTarget := p.targets[w.of.Path]
	var made *steps.Answer
	if hasTarget {
		var err error
		if made, err = t.ask(); err != nil {
			r.Complete = err.Error()
			return nil
		}
		r.Asked = append(r.Asked, fact{own(kindSteps, t.label), made.Steps})
	}
	asked, child, err := flags.Asked(said)
	if err != nil {
		p.loses(r, cmp.Or(b.tables.Deaf, err.Error()))
		return nil
	}
	places := p.places(asked, b, temp)
	if child != "" {
		places.not(child)
	}
	r.Asked = append(r.Asked, places.questions(asked)...)
	if places.lost != "" {
		p.loses(r, places.lost)
		return nil
	}
	p.forget(name, r.Unit)
	if places.unsure != nil {
		r.Asked = append(r.Asked, fact{own(kindUnsure, r.Unit), p.noteUnsure(name, r.Unit, places.unsure)})
	}
	says := "the program " + b.content
	record, err := p.whatRan(b, started, said)
	if err == nil && places.itself {
		err = errors.New("it read its own program")
	}
	if err == nil && places.unsure != nil {
		err = errors.New(strings.Join(places.unsure.Reasons, "; "))
	}
	if err == nil {
		by, rests, unknown := p.whoMade(ctx, b.code, w, record, before)
		r.Asked = append(r.Asked, rests...)
		if err = unknown; err == nil {
			says = by
		}
	}
	if err != nil {
		r.Used = &used{Keys: keysOf(map[int][]uint64{keyFile: {0}})}
		if hasTarget {
			// Another program can have read each file that Bazel lays beside the test.
			r.Asked = append(r.Asked, fact{own(kindData, t.label), made.Data})
		}
		fmt.Fprintf(os.Stderr, "gotests: %s is kept only while its program is the same file: %v\n", r.Unit, err)
	} else {
		keys := map[int][]uint64{keyStart: {0}, keyBuild: {0}}
		for id := range record.Ran {
			keys[keyCode] = append(keys[keyCode], numberOf(id))
		}
		for id := range record.Places {
			keys[keyPlace] = append(keys[keyPlace], numberOf(id))
		}
		for id := range record.Numbers {
			keys[keyNumber] = append(keys[keyNumber], numberOf(id))
		}
		for _, test := range tests {
			keys[keyTest] = append(keys[keyTest], numberOf(test))
		}
		r.Used = &used{Keys: keysOf(keys)}
		if err := p.note(b.program, name, r.Unit, record.Ran); err != nil {
			fmt.Fprintf(os.Stderr, "gotests: %s leaves no note of what ran: %v\n", r.Unit, err)
		}
	}
	if w.kind == aMaker {
		if r.Outputs == nil {
			r.Outputs = map[string]output{}
		}
		r.Outputs[outRan] = output{"text": says}
	}
	return nil
}

// loses says why a process has no record that anybody can use.
func (p *plugin) loses(r *ran, why string) {
	r.Complete = why
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lost[r.Unit] = []string{why}
}

// whatRan is the record of a process, or says why there is none that holds all that it used.
func (p *plugin) whatRan(b *binary, tests []string, dir string) (*groups.Record, error) {
	said, err := b.tables.Read(dir)
	if err != nil {
		return nil, err
	}
	if said.Started != "" {
		return nil, fmt.Errorf("it started %s, and nobody hears what that one used", said.Started)
	}
	if b.foreign != "" {
		return nil, fmt.Errorf("%s has C or assembly code, and nobody hears what of it ran", b.foreign)
	}
	// It refuses a record that lacks one of the tests, or holds what the analysis does not know, and each one where the analysis gave up.
	return b.code.Record(tests, said)
}

// saysOf is a digest of all that a process ran, with what it is made of, and of what it was told.
func saysOf(r *groups.Record) string {
	var all []string
	for id, code := range r.Ran {
		all = append(all, id+" "+code)
	}
	for id, at := range r.Places {
		all = append(all, "the place of "+id+" "+at)
	}
	for id, number := range r.Numbers {
		all = append(all, "the number of "+id+" "+number)
	}
	slices.Sort(all)
	return digest(all...)
}

// straight gives a whole name without two dots in it, and what it went by for that: links, as two dots behind one lead out of the directory to
// which it leads and not back, and the directories that it left by two dots, without which it means nothing. made says where a link led that a
// process made, which can be gone by now. With those the name can mean others as well, which can have two dots in them.
func straight(name string, made map[string][]string) (at string, by, others []string) {
	at = "/"
	parts := strings.Split(name, "/")
	// The system follows at most 40 links too, and no name has more parts than this.
	for steps := 0; len(parts) > 0 && steps < 1<<14; steps++ {
		part := parts[0]
		parts = parts[1:]
		if part == ".." {
			if at != "/" {
				by = append(by, at)
			}
			at = filepath.Dir(at)
			continue
		}
		at = filepath.Join(at, part)
		if part == "" || !slices.Contains(parts, "..") {
			continue
		}
		for _, to := range made[at] {
			others = append(others, to+"/"+strings.Join(parts, "/"))
		}
		if to, err := os.Readlink(at); err == nil {
			by = append(by, at)
			if at = filepath.Dir(at); filepath.IsAbs(to) {
				at = "/"
			}
			parts = append(strings.Split(to, "/"), parts...)
		}
	}
	return at, by, others
}

// removeAll removes a directory also where a test took the right to write away from one in it.
func removeAll(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	_ = filepath.WalkDir(dir, func(name string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(name, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, "gotests:", err)
	}
}
