package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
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
}

// errUnbuilt is how the unit of a program ends that was not built. What the compiler said is shown before.
var errUnbuilt = errors.New("its program was not built")

// unbuilt is what the go command said of a program that it could not build.
type unbuilt struct{ error }

// build builds the program and says what it is made of. The two go side by side, because the go command needs nothing of what the analysis
// finds, and each of them keeps a processor or more busy for a good part of a run.
func (p *plugin) build(ctx context.Context, of listed) (*binary, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var b *binary
	var failed error
	var compiling sync.WaitGroup
	a, err := p.analyse(ctx, of, func(source *analysis.Binary) {
		compiling.Go(func() { b, failed = p.compile(ctx, of, source) })
	})
	if err != nil {
		stop()
	}
	compiling.Wait()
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
	if a.code, err = groups.Of(a.source, started); err != nil {
		return nil, err
	}
	// The unit of the program can have been kept, and then its record is from the files as they were when the engine looked, which is
	// after this program began.
	b.doubt = changedSince(a.source, p.began)
	return b, nil
}

// compile builds the program. Its directory is the same each time, so the go command finds what it built there before.
func (p *plugin) compile(ctx context.Context, of listed, source *analysis.Binary) (*binary, error) {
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
	test := func(env []string, program string, more ...string) error {
		args := slices.Concat([]string{"test", "-c", "-vet=off", "-buildvcs=false", "-o", b.file}, more, p.options.args(), []string{of.Path})
		_, err := commandWith(ctx, env, p.root, program, args...)
		return err
	}
	program, env := tables.Go()
	// go test leaves out what only a debugger reads, and go test -c does not. The names of the symbols stay, because one of them says what starts.
	if err := test(env, program, "-overlay="+overlay, "-ldflags=-w", "-gcflags=all=-dwarf=false"); err != nil {
		// The copies with flags have other names and columns, so what somebody reads comes from a build of the files themselves.
		if plain := test(nil, "go"); plain != nil {
			err = plain
		} else {
			err = fmt.Errorf("it compiles, and its copy with flags does not, which is a fault of this plug-in:\n%w", err)
		}
		return nil, unbuilt{err}
	}
	if b.content, err = contentOf(ctx, p.root, b.file); err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, "gotests: built %s in %.1f s\n", of.Name, time.Since(began).Seconds())
	return b, nil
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

// runTests runs the tests of a unit in one process and says what it used.
func (p *plugin) runTests(ctx context.Context, w work, r *ran) error {
	b, err := p.binary(ctx, w.of)
	if err != nil {
		return err
	}
	p.processes <- struct{}{}
	defer func() { <-p.processes }()
	// Both have short names, because the path of a socket may not be long.
	temp, err := os.MkdirTemp("", "gt")
	if err != nil {
		return err
	}
	defer removeAll(temp)
	said, err := os.MkdirTemp("", "gr")
	if err != nil {
		return err
	}
	defer removeAll(said)
	if err := flags.Ready(said); err != nil {
		return err
	}
	quoted := make([]string, len(w.tests))
	for i, name := range w.tests {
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
	cmd := exec.CommandContext(limited, b.file, "-test.paniconexit0", "-test.v=test2json", "-test.count=1", "-test.run="+pattern,
		"-test.timeout="+p.time.String(), "-test.parallel="+strconv.Itoa(p.parallel))
	endsWithAll(cmd)
	cmd.Dir = b.dir
	// As with go test, a program that a test left running may hold the output for a while (testWaitDelay in cmd/go/internal/test).
	cmd.WaitDelay = max(5*time.Second, p.time/10)
	programs := filepath.Join(b.settings["GOROOT"], "bin")
	cmd.Env = append(os.Environ(), "TMPDIR="+temp, "PWD="+b.dir, "PATH="+programs+string(filepath.ListSeparator)+os.Getenv("PATH"), flags.DirVariable+"="+said)
	var out, shown bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	var before look
	if _, makes := p.makerIn(w.of.Path); makes && p.made != "" {
		before = p.things(ctx)
	}
	ended := cmd.Run()
	outcomes := read(&out, &shown, func() {})
	skipped := 0
	var bad []string
	for _, test := range w.tests {
		switch outcomes[test].word {
		case "pass":
		case "skip":
			skipped++
		default:
			bad = append(bad, test+": "+cmp.Or(outcomes[test].word, "it did not start"))
		}
	}
	if ended != nil {
		bad = append(bad, "the process ended with "+ended.Error())
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s\n%s", strings.Join(bad, ", "), shown.String())
	}
	if skipped > 0 {
		r.Outputs = map[string]output{"word": {"text": fmt.Sprintf("%d of %d skipped", skipped, len(w.tests))}}
	}
	return p.record(ctx, b, w, r, said, temp, before)
}

// record says what a process used that ended well, which it left in the directory said. What it ran is in its keys. Where nobody can say all
// that it used, as where it started another program, it rests on the built program as a whole, as each result of go test does. before is what
// makers had made when it began.
func (p *plugin) record(ctx context.Context, b *binary, w work, r *ran, said, temp string, before look) error {
	name := w.of.Name
	r.Asked = []any{fact{own(kindLimits, ""), p.limits()}}
	if w.kind == aGroup {
		r.Asked = append(r.Asked, fact{own(kindMembers, name+" "+w.tests[0]), membersOf(w)})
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
	asked, err := flags.Asked(said)
	if err != nil {
		r.Complete = cmp.Or(b.tables.Deaf, err.Error())
		return nil
	}
	r.Asked = append(r.Asked, p.questions(asked, b, temp)...)
	says := "the program " + b.content
	record, err := p.whatRan(b, w, said)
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
		start := uint64(startForTests)
		if w.kind == aStart {
			start = startWhole
		}
		keys := map[int][]uint64{keyStart: {start}, keyBuild: {0}}
		for id := range record.Ran {
			keys[keyCode] = append(keys[keyCode], numberOf(id))
		}
		for id := range record.Places {
			keys[keyPlace] = append(keys[keyPlace], numberOf(id))
		}
		for id := range record.Numbers {
			keys[keyNumber] = append(keys[keyNumber], numberOf(id))
		}
		for _, test := range w.tests {
			keys[keyTest] = append(keys[keyTest], numberOf(test))
		}
		r.Used = &used{Keys: keysOf(keys)}
		if w.kind != aStart {
			if err := p.note(b.program, name, r.Unit, record.Ran); err != nil {
				fmt.Fprintf(os.Stderr, "gotests: %s leaves no note of what ran: %v\n", r.Unit, err)
			}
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

// whatRan is the record of a process, or says why there is none that holds all that it used.
func (p *plugin) whatRan(b *binary, w work, dir string) (*groups.Record, error) {
	said, err := b.tables.Read(dir)
	if err != nil {
		return nil, err
	}
	if said.Started != "" {
		return nil, fmt.Errorf("it started %s, and nobody hears what that one used", said.Started)
	}
	// It refuses a record that lacks one of the tests, or holds what the analysis does not know, and each one where the analysis gave up.
	return b.code.Record(w.tests, said)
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

// questions are those that what a process asked of the file system and of its variables comes to. What is in the process' own directory for
// temporary files is its own doing.
func (p *plugin) questions(all []flags.Ask, b *binary, temp string) (asked []any) {
	seen := map[question]bool{}
	ask := func(q question) {
		if !seen[q] {
			seen[q] = true
			asked = append(asked, q)
		}
	}
	own := func(name string) bool {
		return name == b.file || slices.ContainsFunc([]string{temp, "/proc", "/sys", "/dev"}, func(dir string) bool { return name == dir || strings.HasPrefix(name, dir+"/") })
	}
	at := b.dir
	for _, one := range all {
		verb, name := one.Verb, one.Name
		if verb == "getenv" {
			switch {
			case name == "PWD":
				ask(question{kind: "place"})
			case name == "TMPDIR" || name == flags.DirVariable || slices.Contains(p.where, name):
			default:
				ask(question{kind: "variable", of: name})
			}
			continue
		}
		if !filepath.IsAbs(name) {
			name = at + "/" + name
		}
		name, links := straight(name)
		for _, link := range links {
			if !own(link) {
				ask(question{kind: "link", of: within(p.root, link)})
			}
		}
		if verb == "chdir" {
			at = name
			continue
		}
		if own(name) || slices.Contains(p.where, name) {
			continue
		}
		of := within(p.root, name)
		if info, err := os.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
			ask(question{kind: "link", of: of})
		}
		switch info, err := os.Stat(name); {
		case verb == "open" && err == nil && info.IsDir():
			ask(question{kind: "dir", of: of})
		default:
			ask(question{kind: "file", of: of})
		}
	}
	return asked
}

// straight gives a whole name without two dots in it, and the links that it went by for that: two dots behind a link lead out of the directory to
// which the link leads, and not back.
func straight(name string) (at string, links []string) {
	at = "/"
	parts := strings.Split(name, "/")
	// The system follows at most 40 links too, and no name has more parts than this.
	for steps := 0; len(parts) > 0 && steps < 1<<14; steps++ {
		part := parts[0]
		parts = parts[1:]
		if part == ".." {
			at = filepath.Dir(at)
			continue
		}
		at = filepath.Join(at, part)
		if part == "" || !slices.Contains(parts, "..") {
			continue
		}
		if to, err := os.Readlink(at); err == nil {
			links = append(links, at)
			if at = filepath.Dir(at); filepath.IsAbs(to) {
				at = "/"
			}
			parts = append(strings.Split(to, "/"), parts...)
		}
	}
	return at, links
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
