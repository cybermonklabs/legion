package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
)

const acceptScrubRulesFlag = "accept-scrub-rules"

var wholeScrubRules = regexp.MustCompile(`\A[0-9a-f]{64}\z`)

// acceptedScrubRules is the digest that -accept-scrub-rules names. The flag takes one whole digest: a part of one, or the
// last of several, would take a copy that nobody named.
type acceptedScrubRules string

func (a *acceptedScrubRules) String() string { return string(*a) }

func (a *acceptedScrubRules) Set(digest string) error {
	if *a != "" {
		return errors.New("it is given once, for the one copy that the run uses")
	}
	if !wholeScrubRules.MatchString(digest) {
		return errors.New("it takes the whole digest, 64 lower-case hexadecimal characters")
	}
	*a = acceptedScrubRules(digest)
	return nil
}

// requireFinishedScrub holds a finished copy to what scrubbed it. With -accept-scrub-rules the copy's rules have to be the
// named ones in place of this build's; its seed and its private projects are compared as without it.
func (p copyProgress) requireFinishedScrub(ctx context.Context, opts copyOptions, logger *log.Logger) error {
	if err := p.requireScrubIdentity(ctx, opts); err != nil || opts.AcceptScrubRules == "" {
		return err
	}
	own, err := copyScrubRules()
	if err != nil {
		return fmt.Errorf("digest the scrub's rules: %w", err)
	}
	logger.Printf("copy %s was scrubbed by the privacy rules %s, which -%s takes; this build's are %s", p.copyID, opts.AcceptScrubRules, acceptScrubRulesFlag, own)
	return nil
}

func runScrubRules(args []string, out io.Writer) error {
	fs := newCommandFlagSet("scrub-rules", "", "Prints the digest of this build's privacy rules, which a scrub records in its copy.\n")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("scrub-rules takes no argument, got %q", fs.Arg(0))
	}
	rules, err := copyScrubRules()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, rules)
	return err
}

func scrubRulesCommand(args []string) error { return runScrubRules(args, os.Stdout) }
