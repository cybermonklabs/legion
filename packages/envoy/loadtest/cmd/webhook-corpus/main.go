// Command webhook-corpus makes the load corpus of webhook deliveries that the intake's load runs
// replay, and the mix file it is made at (README.md beside this file).
//
//	webhook-corpus -mix <file> -seed <n> -out <dir> [-payloads <dir>] [-slack <dir>] [-schemas <dir>]
//	webhook-corpus mix -read <file> -reading <text> -out <file>
//
// The first form writes 10,000 deliveries at the mix file's shares and body sizes, and one 2 MiB
// and one 25 MiB body, from the scrubbed recorded payloads alone: each body a file, each
// delivery a line of deliveries.jsonl with the headers its sender sends and a signature under the
// manifest's test secret, and manifest.json with each file's sha256. The same mix file, payloads
// and seed give the same bytes. It refuses an input that holds a host other than
// example.invalid, a string shaped as a credential or a login the scrub did not write, and a
// derived payload that fails its schema.
//
// The second form, the mix builder, makes a mix file from a traffic read: the Prometheus HTTP
// API's answer to a query over the listener's webhook series by route, event, action and hook,
// with their body-size histogram. It refuses a read with no action label.
//
// Each exits 0 when it wrote what it says, 1 on a refusal or a failure, having written no
// manifest or mix file, and 2 on a usage error.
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
	if len(args) > 0 && args[0] == "mix" {
		return runMix(args[1:], stdout, stderr)
	}
	return runGenerate(args, stdout, stderr)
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

func runGenerate(args []string, stdout, stderr io.Writer) int {
	const me = "webhook-corpus"
	flags := flag.NewFlagSet(me, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var cfg generateConfig
	flags.StringVar(&cfg.mixPath, "mix", "", "the mix file (required)")
	flags.Uint64Var(&cfg.seed, "seed", 0, "the seed of the order, the delivery ids and the padding (required)")
	flags.StringVar(&cfg.out, "out", "", "the corpus's directory, new or empty (required)")
	flags.StringVar(&cfg.payloads, "payloads", "scripts/fixtures/github/recorded", "the scrubbed recorded GitHub payloads")
	flags.StringVar(&cfg.slack, "slack", "internal/intake/receiver/testdata/slack", "Slack's published bodies")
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
		fmt.Fprintf(stderr, "%s: usage: %s -mix <file> -seed <n> -out <dir> [-payloads <dir>] [-slack <dir>] [-schemas <dir>], or %s mix -read <file> -reading <text> -out <file>\n", me, me, me)
		return 2
	}
	report, err := writeCorpus(cfg)
	if err != nil {
		return fail(stderr, me, err)
	}
	fmt.Fprintf(stdout, "%s: %s\n", me, report)
	return 0
}

func runMix(args []string, stdout, stderr io.Writer) int {
	const me = "webhook-corpus mix"
	flags := flag.NewFlagSet(me, flag.ContinueOnError)
	flags.SetOutput(stderr)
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
