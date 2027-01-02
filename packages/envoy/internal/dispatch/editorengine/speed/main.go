// Command speed measures how long the editor's engine takes to put a batch of edits on a document.
package main

import (
	"fmt"
	"os"
)

func main() {
	commands := map[string]func([]string) error{"dump": dump, "heap": heap, "one": one, "crowd": crowd, "profile": profile}
	if len(os.Args) < 2 || commands[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, "usage: speed dump|heap|one|crowd|profile [flags]")
		os.Exit(2)
	}
	if err := commands[os.Args[1]](os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "speed:", err)
		os.Exit(1)
	}
}
