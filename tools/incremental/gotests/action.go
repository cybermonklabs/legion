package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// action runs the tests of one recorded binary that do not hold, inside something else that decides when
// tests run, such as a Bazel test action:
//
//	gotests action -engine <program> -binary <file> -analysis <file> -store <dir> [-kept <dir>] [-dir <dir>] [-root <dir>] [-together] [-jobs <n>] [-watched] [-only-list] [<test>...]
//
// Everything comes in as a file: the binary, built with the recorder; the analysis of the sources that it
// was built from; and the store of an earlier run, in -kept, which may be empty. The store with the new
// records goes to -store. It needs no source, no go command, no network and no home directory. Without
// a test's name it takes all tests of the binary, and a shard names its own.
//
// It prints one line for each test, "keep" or "run" with the reason, and then what the tests print. Its
// exit status is 1 where a test fails, as a test binary's is.
func action(args []string) (int, error) {
	fs := flag.NewFlagSet("gotests action", flag.ContinueOnError)
	engine := fs.String("engine", "", "the engine's program")
	binary := fs.String("binary", "", "the test binary, built with the recorder")
	file := fs.String("analysis", "", "the analysis of the sources that the binary was built from")
	store := fs.String("store", "", "the directory that gets the store with the new records")
	kept := fs.String("kept", "", "the store of an earlier run")
	dir := fs.String("dir", ".", "the directory in which the tests run")
	root := fs.String("root", ".", "the directory that the paths in a record start from")
	var w word
	fs.BoolVar(&w.together, "together", false, "run the tests in one process, where somebody has shown that none changes the result of another")
	fs.BoolVar(&w.watched, "watched", false, "a traced run of the binary looked at nothing that its records do not name")
	jobs := fs.Int("jobs", 1, "how many processes may run at the same time")
	onlyList := fs.Bool("only-list", false, "say what holds, and run nothing")
	limit := fs.Duration("timeout", 0, "how long one process may take (default 10m)")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	for _, needed := range [][2]string{{"engine", *engine}, {"binary", *binary}, {"analysis", *file}, {"store", *store}} {
		if needed[1] == "" {
			return 2, fmt.Errorf("-%s is missing", needed[0])
		}
	}
	for _, path := range []*string{engine, binary, dir, root} {
		var err error
		if *path, err = filepath.Abs(*path); err != nil {
			return 2, err
		}
	}
	b, err := analysis.Read(*file)
	if err != nil {
		return 2, err
	}
	if sum, err := digestOf(*binary); err != nil {
		return 2, err
	} else if sum != b.Sum {
		return 2, fmt.Errorf("%s was not made with the analysis %s", *binary, *file)
	}
	if *kept != "" {
		if err := os.CopyFS(*store, os.DirFS(*kept)); err != nil {
			return 2, err
		}
	}
	tests := fs.Args()
	if len(tests) == 0 {
		tests = b.Tests
	}
	for _, test := range tests {
		if !slices.Contains(b.Tests, test) {
			return 2, fmt.Errorf("the binary has no test %s", test)
		}
	}
	made, err := maker(b.Recorder, w)
	if err != nil {
		return 2, err
	}
	h, err := hire(*engine, *store, *root, made)
	if err != nil {
		return 2, err
	}
	stale, err := h.hold(b, tests)
	if err != nil {
		return 2, errors.Join(err, h.end())
	}
	if *onlyList || len(stale) == 0 {
		return 0, h.end()
	}
	work, err := os.MkdirTemp("", "gotests-")
	if err != nil {
		return 2, err
	}
	defer os.RemoveAll(work)
	code, err := h.run(b, *binary, *dir, work, *root, batches(stale, w.together), *jobs, w, limitOr(*limit))
	return code, errors.Join(err, h.end())
}

// hired is the engine as a program that this one drives.
type hired struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	to  *speaker
	out *json.Decoder
}

func hire(engine, store, root, maker string) (*hired, error) {
	cmd := exec.Command(engine, "host", "--store", store, "--root", root, "--maker", "gotests="+maker)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	return &hired{cmd: cmd, in: in, to: &speaker{to: bufio.NewWriter(in)}, out: json.NewDecoder(bufio.NewReader(out))}, cmd.Start()
}

func (h *hired) end() error {
	return errors.Join(h.in.Close(), h.cmd.Wait())
}

// hold hands the engine every answer that the analysis gives, asks which of the tests hold, and gives
// those that do not.
func (h *hired) hold(b *analysis.Binary, tests []string) ([]string, error) {
	known := []any{
		fact{own(kindBuild, b.Name), b.Build},
		fact{own(kindOrder, b.Name), b.Order},
	}
	general := []any{fact{own(kindProcessors, ""), processors()}}
	for _, u := range b.Uses {
		known = append(known, fact{own(kindCode, u.ID), u.Code})
	}
	code := codeOf(b)
	named := map[string]bool{}
	for _, test := range append([]string{"TestMain"}, tests...) {
		for _, id := range both(b.Path, test) {
			if code(id) == false && !named[id] {
				named[id] = true
				known = append(known, fact{own(kindCode, id), false})
			}
		}
	}
	units := make([]unit, len(tests))
	for i, test := range tests {
		units[i] = unit{Unit: unitName(b.Name, test), Asker: b.Name}
		may := [2]any{question{kind: "may_keep", of: units[i].Unit}, nil}
		if b.Unknown == "" && slices.Contains(b.Tests, test) {
			may[1] = "yes"
		}
		general = append(general, may, [2]any{question{kind: "asks", of: units[i].Unit}, full{Value: knownBefore(b.Name)}})
	}
	for _, one := range []map[string]any{
		{"found": map[string]any{"asker": nil, "facts": general}},
		{"found": map[string]any{"asker": b.Name, "facts": known}},
		{"hold": map[string]any{"units": units}},
	} {
		if err := h.to.say(one); err != nil {
			return nil, err
		}
	}
	var stale, holds []string
	err := h.each(func(name string, verdict json.RawMessage) {
		_, test, _ := strings.Cut(name, " ")
		var word map[string]json.RawMessage
		_ = json.Unmarshal(verdict, &word)
		if word["keep"] != nil {
			holds = append(holds, name)
			fmt.Printf("keep %s\n", test)
			return
		}
		stale = append(stale, test)
		fmt.Printf("run  %s: %s\n", test, verdict)
	})
	if err != nil || len(holds) == 0 {
		return stale, err
	}
	if err := h.to.say(map[string]any{"give": map[string]any{"units": holds}}); err != nil {
		return nil, err
	}
	err = h.each(func(name string, verdict json.RawMessage) {
		if !strings.HasPrefix(string(verdict), `{"keep"`) {
			_, test, _ := strings.Cut(name, " ")
			stale = append(stale, test)
			fmt.Printf("run  %s after all: %s\n", test, verdict)
		}
	})
	return stale, err
}

// each reads the engine's verdicts up to its done.
func (h *hired) each(say func(unit string, verdict json.RawMessage)) error {
	for {
		var raw json.RawMessage
		if err := h.out.Decode(&raw); err != nil {
			return fmt.Errorf("the engine said no more: %w", err)
		}
		if string(raw) == `"done"` {
			return nil
		}
		var told struct {
			Verdict *struct {
				Unit    string
				Verdict json.RawMessage
			}
			Failed string
		}
		if err := json.Unmarshal(raw, &told); err != nil {
			return err
		}
		if told.Verdict == nil {
			return fmt.Errorf("the engine: %s", raw)
		}
		say(told.Verdict.Unit, told.Verdict.Verdict)
	}
}

// run runs these processes, prints what they print, and hands the engine the records of their tests.
func (h *hired) run(b *analysis.Binary, binary, dir, work, root string, all [][]string, jobs int, w word, limit time.Duration) (int, error) {
	f := &facts{at: map[fact]int{}}
	code := 0
	err := inTurn(context.Background(), binary, dir, work, all, jobs, limit, os.Stdout, func(i int, one process) error {
		for _, r := range one.ends() {
			if r.Ended != "done" {
				code = 1
			}
		}
		return one.say(h.to, f, b, root, fmt.Sprintf("process %d", i), w, func(test string) string { return unitName(b.Name, test) })
	})
	if err != nil {
		return 2, err
	}
	if err := h.to.say("done"); err != nil {
		return 2, err
	}
	return code, h.each(func(string, json.RawMessage) {})
}

// prepare makes what action takes, where the sources and the go command are:
//
//	gotests prepare -rewrite <program> [-tags <list>] [-race] [-keep <dir>] -binary <file> -analysis <file> <package>
func prepare(args []string) error {
	fs := flag.NewFlagSet("gotests prepare", flag.ContinueOnError)
	var f flags
	rewriter := fs.String("rewrite", "", "the program of tools/reusego/rewrite")
	fs.StringVar(&f.tags, "tags", "", "comma-separated build tags")
	fs.BoolVar(&f.race, "race", false, "build with the race detector")
	keep := fs.String("keep", "", "a directory that keeps the analysis of each package")
	binary := fs.String("binary", "", "the file that gets the test binary")
	file := fs.String("analysis", "", "the file that gets the analysis")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *rewriter == "" || *binary == "" || *file == "" || fs.NArg() != 1 {
		return errors.New("usage: gotests prepare -rewrite <program> -binary <file> -analysis <file> <package>")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	program, err := filepath.Abs(*rewriter)
	if err != nil {
		return err
	}
	b, err := analyse(context.Background(), root, f.options("").Name(fs.Arg(0)), *keep, f)
	if err != nil {
		return err
	}
	if b.Recorder, err = recorder(program); err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "gotests-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	built, err := build(context.Background(), b.Binary, program, root, work, f)
	if err != nil {
		return err
	}
	if same, err := b.same(context.Background(), root, *keep, f); err != nil {
		return err
	} else if !same {
		return errors.New("a file that the binary is built from changed while it was built")
	}
	data, err := os.ReadFile(built)
	if err != nil {
		return err
	}
	if b.Sum, err = digestOf(built); err != nil {
		return err
	}
	return errors.Join(b.Write(*file), os.WriteFile(*binary, data, 0o755))
}

func digestOf(file string) (string, error) {
	data, err := os.ReadFile(file)
	return fmt.Sprintf("%x", sha256.Sum256(data)), err
}
