package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"seed":      runSeed,
		"register":  runRegister,
		"recreate":  runRecreate,
		"poll":      runPoll,
		"await":     runAwait,
		"readhold":  runReadhold,
		"release":   runRelease,
		"judge":     runJudge,
		"listproxy": runListProxy,
		"stale":     runStale,
		"snapshot":  runSnapshot,
		"listrules": runListRules,
		"listjudge": runListJudge,
	}
	run, ok := commands[os.Args[1]]
	if !ok {
		usage()
		os.Exit(2)
	}
	if err := run(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "refillrig %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: refillrig seed|register|recreate|poll|await|readhold|release|judge|listproxy|stale|snapshot|listrules|listjudge [flags]; refillrig <command> -h lists a command's flags")
}
