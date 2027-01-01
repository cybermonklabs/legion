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
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
)

// binary is a built test program, whose functions say that they ran. Doubt says why it may be another one than the analysis read.
type binary struct {
	*program
	file   string
	tables *flags.Tables
	// starters are the numbers of the declarations that can start another program.
	starters map[string]bool
	doubt    string
}

// errUnbuilt is how each process of a program ends that was not built. What the compiler said is shown once.
var errUnbuilt = errors.New("its program was not built")

// build builds the program. Its directory is the same each time, so the go command finds what it built there before.
func (p *plugin) build(ctx context.Context, of listed, a *program) (*binary, error) {
	began := time.Now()
	at := filepath.Join(p.keep, "programs", digest(p.root, of.Name)[:16])
	out := filepath.Join(at, "flags")
	if err := errors.Join(os.RemoveAll(out), os.MkdirAll(out, 0o755)); err != nil {
		return nil, err
	}
	overlay, tables, err := flags.Write(out, a.source)
	if err != nil {
		return nil, err
	}
	b := &binary{program: a, file: filepath.Join(at, path.Base(of.Path)+".test"), tables: tables}
	test := func(more ...string) error {
		args := slices.Concat([]string{"test", "-c", "-vet=off", "-buildvcs=false", "-o", b.file}, more, p.options.args(), []string{of.Path})
		_, err := command(ctx, p.root, "go", args...)
		return err
	}
	if err := test("-overlay=" + overlay); err != nil {
		// The copies with flags have other names and columns, so what somebody reads comes from a build of the files themselves.
		if plain := test(); plain != nil {
			err = plain
		} else {
			err = fmt.Errorf("it compiles, and its copy with flags does not, which is a fault of this plug-in:\n%w", err)
		}
		p.show("program "+of.Name, err.Error())
		return nil, errUnbuilt
	}
	// The unit of the program can have been kept, and then its record is from the files as they were when the engine looked, which is
	// after this program began.
	b.doubt = changedSince(a.source, p.began)
	b.starters = startersOf(a, tables.Starters)
	fmt.Fprintf(os.Stderr, "gotests: built %s in %.1f s\n", of.Name, time.Since(began).Seconds())
	return b, nil
}

// startersOf adds to these declarations each one that reaches one of them through variables alone. A variable can hold the function that
// starts a program, and nothing says that somebody called it there.
func startersOf(a *program, ids []string) map[string]bool {
	out, at := map[string]bool{}, map[string]int{}
	users := make([][]int, len(a.source.Uses))
	for i, u := range a.source.Uses {
		at[u.ID] = i
		for _, j := range u.Refs {
			users[j] = append(users[j], i)
		}
	}
	todo := slices.Clone(ids)
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		i, known := at[id]
		if out[id] {
			continue
		}
		out[id] = true
		if !known || a.source.Uses[i].Kind != "var" {
			continue
		}
		for _, j := range users[i] {
			todo = append(todo, a.source.Uses[j].ID)
		}
	}
	return out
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
	log, flagged := filepath.Join(said, "log"), filepath.Join(said, "ran")
	if err := os.Mkdir(flagged, 0o755); err != nil {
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
		"-test.timeout="+p.time.String(), "-test.parallel="+strconv.Itoa(p.parallel), "-test.testlogfile="+log)
	endsWithAll(cmd)
	cmd.Dir = b.dir
	// As with go test, a program that a test left running may hold the output for a while (testWaitDelay in cmd/go/internal/test).
	cmd.WaitDelay = max(5*time.Second, p.time/10)
	programs := filepath.Join(b.settings["GOROOT"], "bin")
	cmd.Env = append(os.Environ(), "TMPDIR="+temp, "PWD="+b.dir, "PATH="+programs+string(filepath.ListSeparator)+os.Getenv("PATH"), flags.DirVariable+"="+flagged)
	var out, shown bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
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
	return p.record(b, w, r, log, flagged, temp)
}

// record says what a process used that ended well.
func (p *plugin) record(b *binary, w work, r *ran, log, flagged, temp string) error {
	name := w.of.Name
	made := "program " + name
	start := outStart
	if w.kind == aStart {
		start = outStarts
	}
	r.Asked = []any{question{"output", made, outBuild}, question{"output", made, start}, fact{own(kindLimits, ""), p.limits()}}
	if w.kind == aGroup {
		r.Asked = append(r.Asked, fact{own(kindMembers, name+" "+w.tests[0]), membersOf(w)})
		if _, ok := p.makers[w.of.Path]; ok {
			r.Asked = append(r.Asked, question{"output", "maker " + name, outRan})
		}
	}
	incomplete := func(why string) error {
		r.Complete = why
		if w.kind == aMaker {
			p.mu.Lock()
			p.unmade[name] = why
			p.mu.Unlock()
		}
		return nil
	}
	p.mu.Lock()
	unmade := p.unmade[name]
	p.mu.Unlock()
	if why := cmp.Or(b.code.Unknown, b.doubt, unmade); why != "" {
		return incomplete(why)
	}
	ran, err := b.tables.Read(flagged)
	if w.kind == aStart && errors.Is(err, flags.ErrNothing) {
		err = nil // the program has no function of its own that runs before the first test
	}
	if err != nil {
		return incomplete(err.Error())
	}
	// It refuses a record that lacks one of the tests, or holds what the analysis does not know.
	record, err := b.code.Record(w.tests, ran)
	if err != nil {
		return incomplete(err.Error())
	}
	text, err := os.ReadFile(log)
	if err != nil {
		return incomplete(err.Error())
	}
	asked, err := p.logged(string(text), b, temp)
	if err != nil {
		return incomplete(err.Error())
	}
	r.Asked = append(r.Asked, asked...)
	keys := map[int][]uint64{}
	all := false
	for id := range record.Ran {
		keys[keyCode] = append(keys[keyCode], numberOf(id))
		all = all || b.starters[id]
	}
	for _, test := range w.tests {
		keys[keyTest] = append(keys[keyTest], numberOf(test))
	}
	switch {
	case !all:
		r.Used = &used{Keys: keysOf(keys)}
	case !p.asGoTest:
		return incomplete("code ran in it that can start another program, and nobody hears what that one uses")
	}
	// Where used is missing, the process counts as one that used all of the table.
	if w.kind == aMaker {
		if must := p.makers[w.of.Path].ran; must != "" && record.Ran[must] == "" {
			return incomplete("it did not run " + must + ", so what the others copy was there already, and nobody knows what made it")
		}
		if r.Outputs == nil {
			r.Outputs = map[string]output{}
		}
		r.Outputs[outRan] = output{"text": saysOf(record)}
	}
	if w.kind != aStart {
		if err := p.note(b.program, name, r.Unit, record.Ran); err != nil {
			fmt.Fprintf(os.Stderr, "gotests: %s leaves no note of what ran: %v\n", r.Unit, err)
		}
	}
	return nil
}

// saysOf is a digest of all that a process ran, with what it is made of.
func saysOf(r *groups.Record) string {
	var all []string
	for id, code := range r.Ran {
		all = append(all, id+" "+code)
	}
	slices.Sort(all)
	return digest(all...)
}

// logged gives the questions that a process asked of the file system and of its variables, as the testing package wrote them down. What is
// in the process' own directory for temporary files is its own doing.
func (p *plugin) logged(log string, b *binary, temp string) (asked []any, err error) {
	rest, ok := strings.CutPrefix(log, "# test log\n")
	if !ok || rest != "" && !strings.HasSuffix(rest, "\n") {
		return nil, errors.New("the test log is not whole")
	}
	seen := map[question]bool{}
	ask := func(q question) {
		if !seen[q] {
			seen[q] = true
			asked = append(asked, q)
		}
	}
	at := b.dir
	for line := range strings.Lines(rest) {
		verb, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if !ok {
			return nil, fmt.Errorf("the test log holds the line %q", line)
		}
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
			name = filepath.Join(at, name)
		}
		name = filepath.Clean(name)
		if verb == "chdir" {
			at = name
			continue
		}
		if name == b.file || slices.ContainsFunc([]string{temp, "/proc", "/sys", "/dev"}, func(dir string) bool { return name == dir || strings.HasPrefix(name, dir+"/") }) {
			continue
		}
		of := within(p.root, name)
		if info, err := os.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
			ask(question{kind: "link", of: of})
		}
		switch info, err := os.Stat(name); {
		case verb != "open" && verb != "stat":
			return nil, fmt.Errorf("the test log holds the word %q", verb)
		case verb == "open" && err == nil && info.IsDir():
			ask(question{kind: "dir", of: of})
		default:
			ask(question{kind: "file", of: of})
		}
	}
	return asked, nil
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
