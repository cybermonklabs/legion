// Command contractscan is the Go half of the copy scan that `bun run contracts:check` runs
// (docs/contracts.md, "Copies across languages"). It parses each Go file it is given with
// go/parser and prints one JSON document: each declaration the name rule reads whose name the
// request names, each struct whose JSON members, as encoding/json computes them, hold every member
// of one of the request's requirements, each declaration at a path and symbol the request lists,
// independent of shape, and each struct whose members it cannot read, with the reason.
// scripts/contracts/scan.ts runs it beside the TypeScript half
// (packages/contracts/scripts/contracts-scan.ts), whose result has the same shape, and matches
// both with the register's schemas.
//
//	GOWORK=off go -C tools run ./contractscan <root> < request.json
//
// The request is {"names": [...], "requirements": [[...], ...], "files": [...]}, optionally
// with "listed": [{"path": "...", "symbol": "..."}] to retain declarations independent of shape.
// Paths are relative to <root>; without files it reads every .go file `git ls-files -z -co
// --exclude-standard` lists there.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: contractscan <root> < request.json")
		os.Exit(2)
	}
	var req request
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(os.Stderr, "contractscan: the request on stdin is no JSON request: %v\n", err)
		os.Exit(1)
	}
	got, err := scan(os.Args[1], req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contractscan: %v\n", err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(got); err != nil {
		fmt.Fprintf(os.Stderr, "contractscan: %v\n", err)
		os.Exit(1)
	}
}
