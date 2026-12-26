// Command reuse-record turns the raw lines a recorded Go test binary wrote into the records of
// tools/reuse.
//
//	reuse-record -store <directory> -target <bazel label> -run <id> -commit <40 hex digits> \
//	  -writer <name> -exit <status> [-shard <n>] [-answers <file>] <raw file or directory>...
//
// Without -answers each record is answered by the running binary alone, which hashes each
// declaration's own syntax and closes over nothing it refers to, so no such record is complete.
// With it, each mark is answered by the content key of its declaration, and the run also asks how
// the binary was built and what it ran before any test. The file is the one testkeys' answers
// command writes for the same commit and target.
//
// Each path names one raw file or the directory the recorded run wrote them into, which stands for
// every *.jsonl file directly in it, and each test line names the package its test belongs to. The
// command writes one record for each test line, and names on standard error the exit status of a
// run that did not end cleanly, each raw file it could not read whole, each test whose record is
// not complete and each test line it could write no record for. It exits 0 where every record was
// written, 1 where a path could not be read or a record could not be written, and 2 where its
// flags are wrong, a -store that is no absolute path among them.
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
	target := flags.String("target", "", "the Bazel label of the test target that ran")
	run := flags.String("run", "", "the run the raw files came from")
	commit := flags.String("commit", "", "the 40 hex digits of the commit the run was made at")
	writer := flags.String("writer", "", "the name of the writer a later decision trusts or does not")
	shard := flags.Int("shard", 0, "the shard of the test target that ran, counted from 1, and 0 where it has none")
	exit := flags.Int("exit", -1, "the exit status of the test binary, where anything but 0 leaves every record of the run incomplete")
	answersPath := flags.String("answers", "", "the file testkeys' answers command wrote for this commit and target; without it no record is complete")
	if err := flags.Parse(args); err != nil {
		return codeUsage
	}
	for _, needed := range []struct{ flag, value string }{
		{"store", *store},
		{"target", *target},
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
	if *shard < 0 {
		fmt.Fprintf(notes, "reuse-record counts a shard from 1, and was given %d\n", *shard)
		return codeUsage
	}
	if *exit < 0 {
		fmt.Fprintln(notes, "reuse-record needs -exit, the exit status of the test binary the raw files came from")
		return codeUsage
	}
	if flags.NArg() == 0 {
		fmt.Fprintln(notes, "reuse-record needs the path of a raw file or of the directory the run wrote them into")
		return codeUsage
	}
	records, err := reuse.Dir(*store)
	if err != nil {
		fmt.Fprintln(notes, err)
		return codeUsage
	}
	options := convert.Options{Target: *target, Run: *run, Commit: *commit, Writer: *writer, Shard: *shard, Exit: *exit}
	if *answersPath != "" {
		file, err := answers.Read(*answersPath)
		if err != nil {
			fmt.Fprintln(notes, err)
			return codeFailed
		}
		if file.Commit != *commit || file.Target != *target {
			fmt.Fprintf(notes, "reuse-record was given the answers of %s at %s, and records %s at %s\n", file.Target, file.Commit, *target, *commit)
			return codeFailed
		}
		options.Answers = file
	}
	if err := convert.Run(ctx, records, options, flags.Args(), notes); err != nil {
		fmt.Fprintln(notes, err)
		return codeFailed
	}
	return codeWritten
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
