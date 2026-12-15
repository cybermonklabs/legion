package proxyreplay

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const recordUsage = "usage: proxy-record --upstream <https URL> --env <NAME> --out <directory> [--env-prefix <text>] [--env-suffix <text>] -- <command> [args...]"
const replayUsage = "usage: proxy-replay --record <record.json> --bodies <directory> --env <NAME> [--env-prefix <text>] [--env-suffix <text>] -- <command> [args...]"
const verifyUsage = "usage: proxy-verify --record <file> --root <directory> --suffix <text>"

type options struct {
	upstream, out, record, bodies string
	call                          invocation
}

func parseOptions(recording bool, args []string, stdin io.Reader, stdout, stderr io.Writer) (options, int) {
	name, usage := "proxy-replay", replayUsage
	if recording {
		name, usage = "proxy-record", recordUsage
	}
	var options options
	options.call.stdin, options.call.stdout, options.call.stderr = stdin, stdout, stderr
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.call.env, "env", "", "environment variable set to the loopback URL")
	flags.StringVar(&options.call.prefix, "env-prefix", "", "text put before the loopback URL, such as a checksum database's name and a space")
	flags.StringVar(&options.call.suffix, "env-suffix", "", "text appended to the loopback URL")
	if recording {
		flags.StringVar(&options.upstream, "upstream", "", "HTTPS base URL to record")
		flags.StringVar(&options.out, "out", "", "capture output directory")
	} else {
		flags.StringVar(&options.record, "record", "", "response record JSON file")
		flags.StringVar(&options.bodies, "bodies", "", "directory of SHA-256-named bodies")
	}
	printUsage := func(output io.Writer) {
		fmt.Fprintln(output, usage)
		flags.SetOutput(output)
		flags.PrintDefaults()
	}
	separator := slices.Index(args, "--")
	flagArgs := args
	if separator >= 0 {
		flagArgs = args[:separator]
	}
	if err := flags.Parse(flagArgs); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return options, 0
		}
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		printUsage(stderr)
		return options, 2
	}
	if separator < 0 || separator == len(args)-1 || flags.NArg() != 0 || options.call.env == "" || strings.ContainsAny(options.call.env, "=\x00") ||
		(recording && (options.upstream == "" || options.out == "")) ||
		(!recording && (options.record == "" || options.bodies == "")) {
		printUsage(stderr)
		return options, 2
	}
	if recording {
		if err := validateUpstream(options.upstream); err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", name, err)
			return options, 2
		}
	}
	options.call.command = args[separator+1:]
	return options, -1
}

// ExecuteRecord is proxy-record's signal-aware entrypoint. Exit codes are 0 for
// a written capture, 1 for any capture/command failure, and 2 for invalid flags.
func ExecuteRecord(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	options, status := parseOptions(true, args, stdin, stdout, stderr)
	if status >= 0 {
		return status
	}
	recorder, err := NewRecorder(options.upstream, options.out, nil)
	if err != nil {
		fmt.Fprintf(stderr, "proxy-record: %v\n", err)
		return 1
	}
	defer recorder.Close()
	commandErr := serveCommand(ctx, recorder, options.call)
	if err := recorder.Finish(commandErr); err != nil {
		fmt.Fprintf(stderr, "proxy-record: %v\n", err)
		return 1
	}
	return 0
}

// ExecuteReplay verifies the tree before opening a listener or starting a child.
// A latched violation always exits 1; otherwise a failed command's status passes
// through. Other failures exit 1, invalid flags exit 2, and a clean run exits 0.
func ExecuteReplay(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	options, status := parseOptions(false, args, stdin, stdout, stderr)
	if status >= 0 {
		return status
	}
	replay, err := OpenReplay(options.record, options.bodies)
	if err != nil {
		fmt.Fprintf(stderr, "proxy-replay: %v\n", err)
		return 1
	}
	commandErr := serveCommand(ctx, replay, options.call)
	closeErr := replay.Close()
	violations := replay.Violations()
	if len(violations) != 0 {
		for _, request := range violations {
			fmt.Fprintf(stderr, "proxy-replay: unrecorded request %s\n", request)
		}
		return 1
	}
	if closeErr != nil {
		fmt.Fprintf(stderr, "proxy-replay: %v\n", closeErr)
		return 1
	}
	if commandErr != nil {
		fmt.Fprintf(stderr, "proxy-replay: command: %v\n", commandErr)
	}
	return commandStatus(commandErr)
}

// ExecuteVerify exits 0 for a matching tree, 1 for mismatches or read failures,
// and 2 for invalid arguments. Each problem gets its own prefixed stderr line.
func ExecuteVerify(args []string, stdout, stderr io.Writer) int {
	var recordPath, rootDir, suffix string
	flags := flag.NewFlagSet("proxy-verify", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&recordPath, "record", "", "response record JSON file")
	flags.StringVar(&rootDir, "root", "", "root directory of the recorded files")
	flags.StringVar(&suffix, "suffix", "", "suffix of files that must all be recorded")
	printUsage := func(output io.Writer) {
		fmt.Fprintln(output, verifyUsage)
		flags.SetOutput(output)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return 0
		}
		fmt.Fprintf(stderr, "proxy-verify: %v\n", err)
		printUsage(stderr)
		return 2
	}
	if flags.NArg() != 0 || recordPath == "" || rootDir == "" || suffix == "" {
		printUsage(stderr)
		return 2
	}
	fail := func(err error) int {
		problems := []error{err}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			problems = joined.Unwrap()
		}
		for _, problem := range problems {
			fmt.Fprintf(stderr, "proxy-verify: %v\n", problem)
		}
		return 1
	}
	file, err := os.Open(recordPath)
	if err != nil {
		return fail(fmt.Errorf("record %s: %w", recordPath, err))
	}
	record, readErr := ReadRecord(file)
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return fail(fmt.Errorf("record %s: %w", recordPath, err))
	}
	if err := VerifyTree(record, rootDir, suffix); err != nil {
		return fail(err)
	}
	return 0
}
