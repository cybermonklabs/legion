package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sjawhar/legion/tools/reusego/answers"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

// startupFormat names what the start-up answer holds, and buildFormat what the build answer
// holds. A change to either bumps its own line, so answers of two versions are never equal.
const (
	startupFormat = "go-startup/v1"
	buildFormat   = "go-build/v1"
)

const commitDigits = 40

func answersCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("answers", flag.ContinueOnError)
	var c common
	c.register(fs)
	commit := fs.String("commit", "", "the 40 hex digits of the commit this tree holds")
	target := fs.String("target", "", "the Bazel label of the test target whose binary the answers are for")
	out := fs.String("out", "", "the file to write the answers to")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: testkeys answers [flags] -commit <sha> -target <label> -out <file> <package>")
	}
	for _, needed := range [][2]string{{"commit", *commit}, {"target", *target}, {"out", *out}} {
		if needed[1] == "" {
			return fmt.Errorf("answers needs -%s", needed[0])
		}
	}
	if len(*commit) != commitDigits {
		return fmt.Errorf("answers needs %d hex digits in -commit, and was given %q", commitDigits, *commit)
	}
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	e, err := c.engine(st)
	if err != nil {
		return err
	}
	e.NeedGraph = true
	res, err := compute(ctx, e, root, fs.Arg(0), c.options())
	if err != nil {
		return err
	}
	file := answersOf(res, *commit, *target)
	handle, err := os.Create(*out)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Write(handle), handle.Close()); err != nil {
		return err
	}
	if why := file.Why(); why != "" {
		fmt.Fprintf(stdout, "no test of %s gets an answer: %s\n", *target, why)
	} else {
		fmt.Fprintf(stdout, "%s\t%d declarations answered\n", *target, len(file.Decls))
	}
	printStats(stderr, res.Stats)
	printLocal(stderr)
	return nil
}

// answersOf turns one run of the analysis into the answers of its binary. A run that says why no
// test of the binary has a key answers nothing, whatever else it computed: the reason is that the
// analysis cannot see some of what the binary runs, so no closure it built over the rest is whole.
func answersOf(res *keys.Result, commit, target string) *answers.File {
	file := &answers.File{Format: answers.Format, Commit: commit, Target: target, Binary: res.Binary}
	switch {
	case res.Graph == nil:
		file.Unknown = "the analysis gave no declaration graph"
		return file
	case len(res.Tests) == 0:
		file.Unknown = "the binary holds no test, so nothing says whether its packages could be analysed"
		return file
	case res.Tests[0].Unknown != "":
		file.Unknown = res.Tests[0].Unknown
		return file
	}
	parts := res.Graph.Parts(res.Tests[0].Name)
	if parts == nil {
		file.Unknown = "the analysis gave no parts for " + res.Tests[0].Name
		return file
	}
	file.Decls = res.Graph.DeclKeys()
	file.Build = store.Key(append([]string{buildFormat}, parts.Settings...)...)
	file.Startup = startupOf(res, file.Decls, parts.Init)
	return file
}

// startupOf hashes what every test of the binary ran before it: the lines that fix when each
// package's initialization runs, and the content key of each declaration an initialization sets or
// runs. Those keys close over their references, so what the declarations reach needs no walk of
// its own.
func startupOf(res *keys.Result, declKeys map[string]string, init []string) string {
	lines := append([]string{startupFormat, "init"}, init...)
	var running []string
	for _, s := range res.Summaries {
		for _, decl := range s.Decls {
			if decl.Runs {
				running = append(running, "runs "+decl.ID+" "+declKeys[decl.ID])
			}
		}
	}
	slices.Sort(running)
	return store.Key(append(lines, running...)...)
}
