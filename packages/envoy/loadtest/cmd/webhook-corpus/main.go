// Command webhook-corpus makes the load corpus of webhook deliveries that the intake's load runs
// replay, and the mix file it is made at, and scans one JSON body as it scans its inputs (README.md
// beside this file).
//
//	webhook-corpus -mix <file> -seed <n> -out <dir> [-payloads <dir>] [-slack <dir>] [-schemas <dir>]
//	webhook-corpus mix -read <file> -reading <text> -out <file>
//	webhook-corpus scan [<body.json> | -]
//
// The first form writes 10,000 mixed deliveries, two minute templates (2 MiB and 25 MiB),
// and 289 CI-lane bodies totaling 604,604,194 bytes. All supplemental bodies are check_run
// deliveries padded in output.text. Inputs are scrubbed recorded GitHub examples, Slack's
// published callback, schema-checked GitHub derivations and a documented-field Slack mention.
// Each delivery has a body file and a signed deliveries.jsonl entry. manifest.json lists every
// file's sha256 and the test signing secret.
// The same inputs and seed give the same bytes. Unsafe input strings and invalid derivations
// are refused.
//
// The mix builder reads one Prometheus HTTP API vector: delivery counts by route, event, action
// and hook, and body-size buckets by route and le. It requires action on every delivery series,
// keeps the listener's event/action labels and sums hooks. It reports other-action and
// schema-less GitHub pairs and Slack kinds without a generator body with their original-read
// shares. Retained shares normalize separately; route-only histograms include excluded deliveries.
//
// The first two exit 0 when they wrote what they say, 1 on a refusal or a failure, having written
// no manifest or mix file, and 2 on a usage error.
//
// The scan command runs the scan the generator runs on its inputs (scan.go) on one JSON body, the
// file's or standard input's, and prints each finding as <field>: <what>, the field a jq path. It
// exits 0 when it found nothing, 1 when it found something, and 2 on a usage error, a file it
// cannot read or a body that is not one JSON value. scripts/scrub-github-fixture runs it on each
// body it would write.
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
			return runMix(flag.NewFlagSet("webhook-corpus mix", flag.ContinueOnError), args[1:], stdout, stderr)
		case "scan":
			return runScan(flag.NewFlagSet("webhook-corpus scan", flag.ContinueOnError), args[1:], stdout, stderr)
		}
	}
	return runGenerate(flag.NewFlagSet("webhook-corpus", flag.ContinueOnError), args, stdout, stderr)
}

// fail reports err on stderr, each problem of a refusal a line of its own, and answers 1.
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

// runGenerate, runMix and runScan define their form's flags on flags, whose name is the form's, and
// run it.
func runGenerate(flags *flag.FlagSet, args []string, stdout, stderr io.Writer) int {
	me := flags.Name()
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: webhook-corpus -mix <file> -seed <n> -out <dir> [flags]")
		fmt.Fprintln(stderr, "Writes 10,000 mixed deliveries, two check_run minute templates and 289 CI-lane bodies (604,604,194 bytes).")
		flags.PrintDefaults()
	}
	var cfg generateConfig
	flags.StringVar(&cfg.mixPath, "mix", "", "the mix file (required)")
	flags.Uint64Var(&cfg.seed, "seed", 0, "the seed of the order, the delivery ids and the padding (required)")
	flags.StringVar(&cfg.out, "out", "", "the corpus's directory, new or empty (required)")
	flags.StringVar(&cfg.payloads, "payloads", "scripts/fixtures/github/recorded", "the scrubbed recorded GitHub payloads")
	flags.StringVar(&cfg.slack, "slack", "scripts/fixtures/slack", "Slack's published callback, the source of each Slack kind")
	flags.StringVar(&cfg.schemas, "schemas", "loadtest/cmd/webhook-corpus/schemas", "octokit/webhooks' schemas at "+octokitCommit)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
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

func runMix(flags *flag.FlagSet, args []string, stdout, stderr io.Writer) int {
	me := flags.Name()
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: webhook-corpus mix -read <file> -reading <text> -out <file>")
		fmt.Fprintln(stderr, "Builds shares from delivery counts and route histograms from body-size buckets in one API vector.")
		fmt.Fprintln(stderr, "Reports excluded pairs with original-read shares; route histograms still include their deliveries.")
		flags.PrintDefaults()
	}
	read := flags.String("read", "", "the traffic read: the Prometheus HTTP API's answer, as a file (required)")
	reading := flags.String("reading", "", "what the read is, for the mix file's text: its query, its source and when (required)")
	out := flags.String("out", "", "the mix file to write, which must not exist (required)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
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

func runScan(flags *flag.FlagSet, args []string, stdout, stderr io.Writer) int {
	me := flags.Name()
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: webhook-corpus scan [<body.json> | -]")
		fmt.Fprintln(stderr, "Scans one JSON body, the file's or standard input's, as the generator scans its inputs.")
		fmt.Fprintln(stderr, "Prints each finding as <field>: <what>; exits 0 with none, 1 with some, 2 on a usage error, a file it cannot read or a body that is not one JSON value.")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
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
