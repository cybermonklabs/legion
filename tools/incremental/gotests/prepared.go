package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// A prepared binary is for a place that has neither the sources nor the go command, such as a test action of Bazel. There
// everything comes in as a file: the binary, built with the recorder; the analysis of the sources that it was built from;
// and the store of an earlier run. The engine runs what does not hold, and status lists it without running anything:
//
//	incremental-engine run --watch --accept plug-in --store <dir> -- gotests -binary <file> -analysis <file> [-dir <dir>] [<test>...]
//
// It needs no network and no home directory. Without a test's name it takes all tests of the binary, and a shard names
// its own.
type prepared struct {
	*analysed
	file, dir string
}

// readPrepared takes a binary only with the analysis that prepare made with it.
func readPrepared(binary, file, dir string, tests []string) (*prepared, error) {
	b, err := analysis.Read(file)
	if err != nil {
		return nil, err
	}
	if sum, err := digestOf(binary); err != nil {
		return nil, err
	} else if sum != b.Sum {
		return nil, fmt.Errorf("%s was not made with the analysis %s", binary, file)
	}
	for _, test := range tests {
		if !slices.Contains(b.Tests, test) {
			return nil, fmt.Errorf("the binary has no test %s", test)
		}
	}
	if len(tests) > 0 {
		b.Tests = tests
	}
	p := &prepared{analysed: newAnalysed(b)}
	if p.file, err = filepath.Abs(binary); err != nil {
		return nil, err
	}
	p.dir, err = filepath.Abs(dir)
	return p, err
}

// prepare makes a prepared binary, where the sources and the go command are:
//
//	gotests prepare -rewrite <program> [-tags <list>] [-race] [-keep <dir>] -binary <file> -analysis <file> <package>
func prepare(args []string) error {
	fs := flag.NewFlagSet("gotests prepare", flag.ContinueOnError)
	var f flags
	rewriter := fs.String("rewrite", "", "the program of tools/incremental/gotests/reusego/rewrite")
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
	b, err := settled(context.Background(), root, f.options("").Name(fs.Arg(0)), *keep, f)
	if err != nil {
		return err
	}
	if b.Recorder, err = recorder(program); err != nil {
		return err
	}
	at, leave, err := claim([]string{"prepare", root, fs.Arg(0)})
	if err != nil {
		return err
	}
	defer leave()
	work := string(at)
	if err := os.Mkdir(work, 0o755); err != nil {
		return err
	}
	began := time.Now()
	built, err := build(context.Background(), b, program, root, work, f)
	if err != nil {
		return err
	}
	// A file can be another one while the compiler reads it, and the same again now. Its times show that, and nobody looks
	// at the sources after this.
	same := b.holds(context.Background(), root)
	if b.complete != true {
		if same, err = b.same(context.Background(), root, *keep, f, began); err != nil {
			return err
		}
	}
	if changed, err := b.compiler.doubted(context.Background(), root, b.settings); err != nil {
		return err
	} else if changed != "" {
		return errors.New(changed)
	}
	if !same {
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

// settled is an analysis whose files are old enough for their times to show a later change.
func settled(ctx context.Context, root, name, keep string, f flags) (*analysed, error) {
	for range 5 {
		b, err := analyse(ctx, root, name, keep, f, nil)
		if err == nil {
			err = b.refused
		}
		if err != nil || b.complete != true || b.stamps != nil {
			return b, err
		}
		time.Sleep(2 * tick)
	}
	return nil, errors.New("the files that the binary is built from change all the time")
}

func digestOf(file string) (string, error) {
	data, err := os.ReadFile(file)
	return fmt.Sprintf("%x", sha256.Sum256(data)), err
}
