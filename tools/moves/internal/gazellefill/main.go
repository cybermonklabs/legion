// Command gazellefill fills, for one tree's //:gazelle built by the sealed nested Bazel of its module
// graph, a disk cache, a repository contents cache and a vendor directory, and a second disk cache
// of the same build with the C++ toolchains stood in: the action of
// //tools/moves/registry:gazelle_cache. Measurement only.
//
// Usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <out>
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gazellefill:", err)
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	if len(args) != 5 {
		return fmt.Errorf("usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <out>")
	}
	for i, arg := range args {
		if args[i], err = filepath.Abs(arg); err != nil {
			return err
		}
	}
	tree, bazel, listing, modules, out := args[0], args[1], args[2], args[3], args[4]
	work, err := os.MkdirTemp("", "gazellefill-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	checkout := filepath.Join(work, "tree")
	if err := sealedbazel.Unpack(tree, checkout); err != nil {
		return err
	}
	contents := "--repo_contents_cache=" + filepath.Join(out, "repo-contents-cache")
	for _, pass := range []struct {
		name    string
		standIn bool
		steps   [][]string
	}{
		{"default", false, [][]string{
			{"build", "--disk_cache=" + filepath.Join(out, "disk-cache"), contents, "//:gazelle"},
			{"vendor", "--vendor_dir=" + filepath.Join(out, "vendor"), contents, "//:gazelle"},
			{"clean", "--expunge"},
		}},
		{"standin", true, [][]string{
			{"build", "--disk_cache=" + filepath.Join(out, "disk-cache-standin"), "//:gazelle"},
			{"clean", "--expunge"},
		}},
	} {
		sealed, err := sealedbazel.Prepare(filepath.Join(work, "sealed-"+pass.name), sealedbazel.Inputs{
			Bazel: bazel, RepositoryCache: listing, Modules: modules, CPUs: "2", StandIn: pass.standIn,
		})
		if err != nil {
			return err
		}
		base := filepath.Join(work, "output-base-"+pass.name)
		for _, command := range pass.steps {
			start := time.Now()
			cmd := exec.Command(bazel, append([]string{"--output_base=" + base}, command...)...)
			cmd.Dir = checkout
			cmd.Env = append(os.Environ(), "PATH="+sealed.Path, "HOME="+sealed.Home)
			cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("bazel %s: %w", strings.Join(command, " "), err)
			}
			fmt.Fprintf(os.Stderr, "gazellefill: %s %s took %.1f s\n", pass.name, command[0], time.Since(start).Seconds())
		}
	}
	return os.Remove(filepath.Join(out, "vendor", "bazel-external"))
}
