// Command release-go owns the Go commands used by release archives and images.
// Build it once for the machine running Go, with GOWORK=off and the Go tool's
// GOHOSTOS/GOHOSTARCH, then reuse that executable for every target build.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
)

type buildUnit struct {
	Dir, Work, FixedOS string
	Cgo                string
	Flags, Commands    []string
}

func unit(name string) (buildUnit, bool) {
	switch name {
	case "listener":
		return buildUnit{Dir: "packages/envoy", Work: "root", FixedOS: "linux", Flags: []string{"-buildvcs=false"}, Commands: []string{"listener"}}, true
	case "agent-secrets":
		return buildUnit{Dir: "packages/envoy", Work: "root", FixedOS: "linux", Cgo: "0", Flags: []string{"-buildvcs=false"}, Commands: []string{"cipher", "cipher-helper"}}, true
	case "agent-secrets-client":
		return buildUnit{Dir: "packages/envoy", Work: "root", Cgo: "0", Flags: []string{"-buildvcs=false"}, Commands: []string{"cipher"}}, true
	case "infra-plugin":
		return buildUnit{Dir: "packages/envoy/infra", Work: "root", Cgo: "0", Flags: []string{"-trimpath", "-buildvcs=false"}, Commands: []string{"pulumi-resource-envoy-infra"}}, true
	case "infra-cli":
		return buildUnit{Dir: "packages/envoy/infra", Work: "root", Cgo: "0", Flags: []string{"-trimpath", "-buildvcs=false"}, Commands: []string{"envoy-infra"}}, true
	case "server-image":
		return buildUnit{Dir: "packages/envoy", Work: "off", Cgo: "0", Commands: []string{"listener", "dispatch", "cipherd", "cipher"}}, true
	case "merge-window-image":
		return buildUnit{Dir: "packages/envoy", Work: "off", Cgo: "0", Flags: []string{"-trimpath"}, Commands: []string{"merge-window"}}, true
	case "worker-legion":
		return buildUnit{Dir: "packages/daemon", Work: "worker", Cgo: "0", Commands: []string{"legion"}}, true
	case "worker-agent-secrets":
		return buildUnit{Dir: "packages/envoy", Work: "worker", Cgo: "0", Commands: []string{"cipher"}}, true
	default:
		return buildUnit{}, false
	}
}

func platform(u buildUnit, target string) (string, string, error) {
	if u.FixedOS != "" && !strings.Contains(target, "/") {
		target = u.FixedOS + "/" + target
	}
	parts := strings.Split(target, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.ContainsFunc(target, func(c rune) bool {
		return c != '/' && c != '_' && (c < 'a' || c > 'z') && (c < '0' || c > '9')
	}) {
		return "", "", fmt.Errorf("invalid platform %q", target)
	}
	if u.FixedOS != "" && parts[0] != u.FixedOS {
		return "", "", fmt.Errorf("build requires GOOS=%s", u.FixedOS)
	}
	return parts[0], parts[1], nil
}

func goCommand(args, env []string, stdout, stderr io.Writer) int {
	cmd := exec.Command("go", args...)
	cmd.Env, cmd.Stdout, cmd.Stderr, cmd.Stdin = env, stdout, stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode()
		}
		fmt.Fprintf(stderr, "release-go: %v\n", err)
		return 2
	}
	return 0
}

func run(args []string, stdout, stderr io.Writer) int {
	refuse := func(format string, values ...any) int {
		fmt.Fprintf(stderr, "release-go: "+format+"\n", values...)
		return 2
	}
	if len(args) > 0 && args[0] == "workspace-edit" {
		if len(args) != 2 {
			return refuse("workspace-edit takes one go.work path")
		}
		return goCommand([]string{"work", "edit", "-dropuse=./packages/envoy/infra", "-dropuse=./tools", args[1]},
			append(os.Environ(), "GOWORK=off"), stdout, stderr)
	}
	if len(args) < 2 {
		return refuse("expected a mode and unit")
	}
	mode, name := args[0], args[1]
	u, ok := unit(name)
	if !ok {
		return refuse("unknown unit %q", name)
	}
	args = args[2:]
	if mode == "workspace" {
		if len(args) != 0 {
			return refuse("workspace takes a unit alone")
		}
		fmt.Fprintln(stdout, u.Work)
		return 0
	}
	if len(args) == 0 {
		return refuse("%s needs a platform", mode)
	}
	goos, goarch, err := platform(u, args[0])
	if err != nil {
		return refuse("%s: %v", name, err)
	}
	args = args[1:]
	if mode == "platform" {
		if len(args) != 0 {
			return refuse("platform takes one target")
		}
		fmt.Fprintf(stdout, "%s/%s\n", goos, goarch)
		return 0
	}
	// os/exec keeps the last value of a repeated environment key.
	env := append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
	if u.Cgo != "" {
		env = append(env, "CGO_ENABLED="+u.Cgo)
	}
	if u.Work == "off" {
		env = append(env, "GOWORK=off")
	}
	dir := os.Getenv("RELEASE_GO_DIR")
	if dir == "" {
		dir = u.Dir
	}
	command := []string{"-C", dir, mode}
	switch mode {
	case "build":
		if len(args) < 2 || len(args) > 3 {
			return refuse("build takes a command, output and optional ldflags")
		}
		if !slices.Contains(u.Commands, args[0]) {
			return refuse("unknown command %q for %s", args[0], name)
		}
		command = append(command, u.Flags...)
		if len(args) == 3 {
			command = append(command, "-ldflags", args[2])
		}
		command = append(command, "-o", args[1], "./cmd/"+args[0])
	case "list":
		format := false
		for _, arg := range args {
			if format {
				format = false
				continue
			}
			switch {
			case arg == "-deps", strings.HasPrefix(arg, "-f="):
			case arg == "-f":
				format = true
			default:
				return refuse("list takes -deps and -f, not a package or build override: %s", arg)
			}
		}
		if format {
			return refuse("-f needs a format")
		}
		command = append(command, u.Flags...)
		command = append(command, args...)
		for _, name := range u.Commands {
			command = append(command, "./cmd/"+name)
		}
	case "env":
		command = append(command, args...)
	default:
		return refuse("unknown mode %q", mode)
	}
	return goCommand(command, env, stdout, stderr)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
