package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	if filepath.Base(os.Args[0]) == "go" {
		if err := standInForBuild(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	if slices.Equal(os.Args[1:], []string{"session", "view", "--self", "--json"}) {
		os.Exit(fixtureSession())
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

func fixtureSession() int {
	for _, entry := range os.Environ() {
		if name, value, _ := strings.Cut(entry, "="); value == "inherited" {
			fmt.Fprintln(os.Stderr, "fixture inherited", name)
			return 2
		}
	}
	parent, err := parentCommand()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	failure := os.Getenv("LEGION_TEST_SHIP_FAILURE")
	host := slices.Contains([]string{"omp", "claude", "codex"}, parent) && failure != "host ignored"
	mode := "plain"
	if host {
		mode = "host"
	}
	archive := filepath.Base(filepath.Dir(filepath.Dir(os.Args[0])))
	if err := os.WriteFile(filepath.Join(os.Getenv("LEGION_TEST_SHIP_SESSIONS"), archive+"-"+mode), []byte(parent+"\n"), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if host && failure == "host stdout" {
		fmt.Println("unexpected output")
	}
	switch {
	case host && failure == "missing socket":
		fmt.Fprintln(os.Stderr, `{"code":"UNKNOWN_IDENTITY"}`)
	case host, failure == "plain seen as host":
		fmt.Fprintln(os.Stderr, `{"code":"UNKNOWN_IDENTITY","message":"Set ENVOY_AGENT_SOCKET"}`)
	default:
		fmt.Fprintln(os.Stderr, `{"code":"NO_SESSION"}`)
	}
	if host && failure == "host exits 0" {
		return 0
	}
	return 1
}

func standInForBuild(args []string) error {
	if len(args) != 6 || !slices.Equal(args[:4], []string{"build", "-trimpath", "-buildvcs=false", "-o"}) {
		return fmt.Errorf("unexpected Go build arguments: %q", args)
	}
	if _, err := os.Stat(filepath.Join(args[5], "main.go")); err != nil {
		return err
	}
	return os.WriteFile(args[4], []byte("fixture binary\n"), 0o755)
}
