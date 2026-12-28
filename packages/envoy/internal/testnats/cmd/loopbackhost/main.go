package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "loopbackhost: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("loopbackhost", flag.ContinueOnError)
	owner := flags.Int("owner", 0, "the process id the claim is held for (a script's $$)")
	release := flags.String("release", "", "remove the owner's claim on this address instead of claiming one")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	}
	if *owner <= 0 {
		return fmt.Errorf("-owner names no process id")
	}
	if *release != "" {
		return testport.Release(testport.ClaimDir(), *release, *owner)
	}
	host, err := testport.Claim(testport.ClaimDir(), *owner)
	if err != nil {
		return err
	}
	fmt.Println(host)
	return nil
}
