package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

func main() {
	if filepath.Base(os.Args[0]) == "go" {
		if err := standInForBuild(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	if len(os.Args) != 2 {
		os.Exit(2)
	}
	name := filepath.Base(os.Args[0])
	failure := ""
	if name == "beta" {
		failure = os.Getenv("LEGION_TEST_SHIP_FAILURE")
	}
	switch os.Args[1] {
	case "--version":
		switch failure {
		case "wrong version":
			fmt.Println("beta 9.9.9")
		case "extra version line":
			fmt.Print("beta 1.2.3\n\n")
		case "version fails":
			os.Exit(2)
		default:
			fmt.Println(name, "1.2.3")
		}
	case "--help":
		if failure == "help fails" {
			os.Exit(2)
		}
	default:
		os.Exit(2)
	}
}

func standInForBuild(args []string) error {
	if len(args) != 8 || !slices.Equal(args[:6], []string{"build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w", "-o"}) {
		return fmt.Errorf("unexpected Go build arguments: %q", args)
	}
	if _, err := os.Stat(filepath.Join(args[7], "main.go")); err != nil {
		return err
	}
	return os.WriteFile(args[6], []byte("fixture binary\n"), 0o755)
}
