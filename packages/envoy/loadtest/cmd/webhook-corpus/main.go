package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "mix":
			return runMix(args[1:], stdout, stderr)
		case "scan":
			return runScan(args[1:], stdout, stderr)
		}
	}
	return runGenerate(args, stdout, stderr)
}

func fail(stderr io.Writer, me string, err error) int {
	var r *refusal
	if errors.As(err, &r) {
		for _, p := range r.problems {
			fmt.Fprintf(stderr, "%s: refused: %s\n", me, p)
		}
		fmt.Fprintf(stderr, "%s: wrote nothing\n", me)
		return 1
	}
	fmt.Fprintf(stderr, "%s: %v\n", me, err)
	return 1
}

func runGenerate(args []string, stdout, stderr io.Writer) int {
	const me = "webhook-corpus"
	var cfg generateConfig
	flags := generateFlags(&cfg)
	flags.SetOutput(stderr)
	if code, done := parseFlags(flags, args, stdout); done {
		return code
	}
	seeded := false
	flags.Visit(func(f *flag.Flag) { seeded = seeded || f.Name == "seed" })
	if flags.NArg() > 0 || cfg.mixPath == "" || cfg.out == "" || !seeded {
		fmt.Fprintf(stderr, "%s: usage: %s -mix <file> -seed <n> -out <dir> [-payloads <dir>] [-slack <dir>] [-schemas <dir>], %s mix -read <file> -reading <text> -out <file>, or %s scan [<body.json> | -]\n", me, me, me, me)
		return 2
	}
	report, err := writeCorpus(cfg)
	if err != nil {
		return fail(stderr, me, err)
	}
	fmt.Fprintf(stdout, "%s: %s\n", me, report)
	return 0
}

func generateFlags(cfg *generateConfig) *flag.FlagSet {
	flags := flag.NewFlagSet("webhook-corpus", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: webhook-corpus -mix <file> -seed <n> -out <dir> [flags]")
		_, _ = fmt.Fprintln(flags.Output(), "Writes 10,000 mixed deliveries, two check_run minute templates and 289 CI-lane bodies (604,604,194 bytes).")
		_, _ = fmt.Fprintln(flags.Output(), `Run "webhook-corpus mix -h" or "webhook-corpus scan -h" for the mix and scan commands.`)
		flags.PrintDefaults()
	}
	flags.StringVar(&cfg.mixPath, "mix", "", "the mix file (required)")
	flags.Uint64Var(&cfg.seed, "seed", 0, "the seed of the order, the delivery ids and the padding (required)")
	flags.StringVar(&cfg.out, "out", "", "the corpus's directory, new or empty (required)")
	flags.StringVar(&cfg.payloads, "payloads", "scripts/fixtures/github/recorded", "the scrubbed recorded GitHub payloads")
	flags.StringVar(&cfg.slack, "slack", "scripts/fixtures/slack", "the directory of Slack's published callback, event_callback.json, the source of each Slack kind")
	flags.StringVar(&cfg.schemas, "schemas", "loadtest/cmd/webhook-corpus/schemas", "octokit/webhooks' schemas at "+octokitCommit)
	return flags
}

func runMix(args []string, stdout, stderr io.Writer) int {
	const me = "webhook-corpus mix"
	flags, read, reading, out := mixFlags()
	flags.SetOutput(stderr)
	if code, done := parseFlags(flags, args, stdout); done {
		return code
	}
	if flags.NArg() > 0 || *read == "" || *reading == "" || *out == "" {
		fmt.Fprintf(stderr, "%s: usage: %s -read <file> -reading <text> -out <file>\n", me, me)
		return 2
	}
	b, err := os.ReadFile(*read)
	if err != nil {
		return fail(stderr, me, err)
	}
	mix, err := buildMix(b, *read, *reading)
	if err != nil {
		return fail(stderr, me, err)
	}
	text, err := encodeMix(mix)
	if err != nil {
		return fail(stderr, me, err)
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fail(stderr, me, err)
	}
	if _, err := f.Write(text); err != nil {
		f.Close()
		return fail(stderr, me, err)
	}
	if err := f.Close(); err != nil {
		return fail(stderr, me, err)
	}
	fmt.Fprintf(stdout, "%s: wrote %s: %d pairs on %d routes\n", me, *out, len(mix.Pairs), len(mix.Routes))
	return 0
}

func mixFlags() (flags *flag.FlagSet, read, reading, out *string) {
	flags = flag.NewFlagSet("webhook-corpus mix", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: webhook-corpus mix -read <file> -reading <text> -out <file>")
		_, _ = fmt.Fprintln(flags.Output(), "Builds shares from delivery counts and route histograms from body-size buckets in one API vector.")
		_, _ = fmt.Fprintln(flags.Output(), "Reports excluded pairs with original-read shares; route histograms still include their deliveries.")
		flags.PrintDefaults()
	}
	read = flags.String("read", "", "the traffic read: the Prometheus HTTP API's answer, as a file (required)")
	reading = flags.String("reading", "", "what the read is, for the mix file's text: its query, its source and when (required)")
	out = flags.String("out", "", "the mix file to write, which must not exist (required)")
	return flags, read, reading, out
}

func runScan(args []string, stdout, stderr io.Writer) int {
	const me = "webhook-corpus scan"
	flags := scanFlags()
	flags.SetOutput(stderr)
	if code, done := parseFlags(flags, args, stdout); done {
		return code
	}
	if flags.NArg() > 1 {
		fmt.Fprintf(stderr, "%s: usage: %s [<body.json> | -]\n", me, me)
		return 2
	}
	var b []byte
	var err error
	if flags.NArg() == 0 || flags.Arg(0) == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(flags.Arg(0))
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", me, err)
		return 2
	}
	doc, err := decodeJSON(b)
	if err != nil {
		fmt.Fprintf(stderr, "%s: the body is not one JSON value: %v\n", me, err)
		return 2
	}
	findings := scanFields(doc)
	for _, f := range findings {
		fmt.Fprintln(stdout, f)
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

func scanFlags() *flag.FlagSet {
	flags := flag.NewFlagSet("webhook-corpus scan", flag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "Usage: webhook-corpus scan [<body.json> | -]")
		_, _ = fmt.Fprintln(flags.Output(), "Scans one JSON body, the file's or standard input's, as the generator scans its inputs.")
		_, _ = fmt.Fprintln(flags.Output(), "Prints each finding as <field>: <what>; exits 0 with none, 1 with some, 2 on a usage error, a file it cannot read or a body that is not one JSON value.")
		flags.PrintDefaults()
	}
	return flags
}

func parseFlags(flags *flag.FlagSet, args []string, stdout io.Writer) (code int, done bool) {
	usage := flags.Usage
	flags.Usage = func() {}
	err := flags.Parse(args)
	flags.Usage = usage
	switch {
	case err == nil:
		return 0, false
	case errors.Is(err, flag.ErrHelp):
		flags.SetOutput(stdout)
		flags.Usage()
		return 0, true
	}
	flags.Usage()
	return 2, true
}
