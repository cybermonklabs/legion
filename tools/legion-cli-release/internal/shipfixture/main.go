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
		if err := fixtureSession(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(1)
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

func fixtureSession() error {
	for _, name := range []string{
		"ENVOY_AGENT_SOCKET", "OMP_SESSION_ID", "AGENT_SESSION_OMP_ID", "ENVOY_SESSION_ID",
		"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "DISPATCH_SESSION_ID",
	} {
		if _, present := os.LookupEnv(name); present {
			return fmt.Errorf("fixture inherited %s", name)
		}
	}
	parent, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", os.Getppid()))
	if err != nil {
		return err
	}
	host := strings.TrimSpace(string(parent)) == "omp"
	mode := "plain"
	if host {
		mode = "host"
	}
	archive := filepath.Base(filepath.Dir(filepath.Dir(os.Args[0])))
	if err := os.WriteFile(filepath.Join(os.Getenv("LEGION_TEST_SHIP_SESSIONS"), archive+"-"+mode), nil, 0o644); err != nil {
		return err
	}
	failure := os.Getenv("LEGION_TEST_SHIP_FAILURE")
	if host && failure == "host stdout" {
		fmt.Println("unexpected output")
	}
	switch {
	case host && failure == "missing socket":
		fmt.Fprintln(os.Stderr, `{"code":"UNKNOWN_IDENTITY"}`)
	case host && failure != "host ignored", !host && failure == "plain seen as host":
		fmt.Fprintln(os.Stderr, `{"code":"UNKNOWN_IDENTITY","detail":"Set ENVOY_AGENT_SOCKET"}`)
	default:
		fmt.Fprintln(os.Stderr, `{"code":"NO_SESSION"}`)
	}
	return nil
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
