// Command reuse-record turns what recorded Go tests left in their undeclared outputs into the
// records of tools/reuse.
//
//	reuse-record -store <directory> -run <id> -commit <40 hex digits> -writer <name> \
//	  [-answers <file>] <directory>...
//
// Each directory is the directory reuse of one test's undeclared outputs: the run file its runner
// wrote, which names the test target, the shard and the exit status of the test binary, beside the
// raw files of the test binary. All of them are runs of one target where -answers is given.
//
// Without -answers each record is answered by the running binary alone, which hashes each
// declaration's own syntax and closes over nothing it refers to, so no such record is complete.
// With it, each mark is answered by the content key of its declaration, and the run also asks how
// the binary was built and what it ran before any test. The file is the one testkeys' answers
// command writes for the same commit and target.
//
// The command writes one record for each test line, and names on standard error the exit status of a
// run that did not end cleanly, each raw file it could not read whole, each test whose record is
// not complete and each test line it could write no record for. A fault in one directory stops none
// of the others. It exits 0 where every record was written, 1 where a directory could not be read or
// a record could not be written, and 2 where its flags are wrong, a -store that is no absolute path
// among them.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reusego/answers"
	"github.com/sjawhar/legion/tools/reusego/record/convert"
)

const (
	codeWritten = 0
	codeFailed  = 1
	codeUsage   = 2

	commitDigits = 40
)

func main() {
	os.Exit(command(context.Background(), os.Args[1:], os.Stderr))
}

func command(ctx context.Context, args []string, notes io.Writer) int {
	flags := flag.NewFlagSet("reuse-record", flag.ContinueOnError)
	flags.SetOutput(notes)
	store := flags.String("store", "", "the directory of the record store to write to")
	run := flags.String("run", "", "the run the tests ran in")
	commit := flags.String("commit", "", "the 40 hex digits of the commit the run was made at")
	writer := flags.String("writer", "", "the name of the writer a later decision trusts or does not")
	answersPath := flags.String("answers", "", "the file testkeys' answers command wrote for this commit and target; without it no record is complete")
	if err := flags.Parse(args); err != nil {
		return codeUsage
	}
	for _, needed := range []struct{ flag, value string }{
		{"store", *store},
		{"run", *run},
		{"commit", *commit},
		{"writer", *writer},
	} {
		if needed.value == "" {
			fmt.Fprintf(notes, "reuse-record needs -%s\n", needed.flag)
			return codeUsage
		}
	}
	if !isCommit(*commit) {
		fmt.Fprintf(notes, "reuse-record needs %d hex digits in -commit, and was given %q\n", commitDigits, *commit)
		return codeUsage
	}
	if flags.NArg() == 0 {
		fmt.Fprintln(notes, "reuse-record needs the directory reuse of a recorded test's undeclared outputs")
		return codeUsage
	}
	records, err := reuse.Dir(*store)
	if err != nil {
		fmt.Fprintln(notes, err)
		return codeUsage
	}
	var file *answers.File
	if *answersPath != "" {
		if file, err = answers.Read(*answersPath); err != nil {
			fmt.Fprintln(notes, err)
			return codeFailed
		}
	}
	code := codeWritten
	for _, dir := range flags.Args() {
		options := convert.Options{Run: *run, Commit: *commit, Writer: *writer, Answers: file}
		if err := record(ctx, records, options, dir, notes); err != nil {
			fmt.Fprintln(notes, err)
			code = codeFailed
		}
	}
	return code
}

func record(ctx context.Context, records reuse.Store, options convert.Options, dir string, notes io.Writer) error {
	ran, err := convert.ReadRun(dir)
	if err != nil {
		return err
	}
	if file := options.Answers; file != nil && (file.Commit != options.Commit || file.Target != ran.Target) {
		return fmt.Errorf("reuse-record was given the answers of %s at %s, and %s holds a run of %s at %s", file.Target, file.Commit, dir, ran.Target, options.Commit)
	}
	options.Target, options.Shard, options.Exit = ran.Target, ran.Shard, ran.Exit
	return convert.Run(ctx, records, options, []string{convert.RawDir(dir)}, notes)
}

func isCommit(commit string) bool {
	if len(commit) != commitDigits {
		return false
	}
	for i := range len(commit) {
		switch c := commit[i]; {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}
