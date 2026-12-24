// Command gazellefill fills a Bazel disk cache with one build of a tree's //:gazelle by the sealed
// nested Bazel of its module graph, the action of //tools/moves/registry:gazelle_cache.
//
// Usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <disk cache>
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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
		return fmt.Errorf("usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <disk cache>")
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
	sealed, err := sealedbazel.Prepare(filepath.Join(work, "sealed"), sealedbazel.Inputs{
		Bazel: bazel, RepositoryCache: listing, Modules: modules, CPUs: "2",
	})
	if err != nil {
		return err
	}
	checkout := filepath.Join(work, "tree")
	if err := sealedbazel.Unpack(tree, checkout); err != nil {
		return err
	}
	base := filepath.Join(work, "output-base")
	for _, command := range [][]string{{"build", "--disk_cache=" + out, "//:gazelle"}, {"clean", "--expunge"}} {
		cmd := exec.Command(bazel, append([]string{"--output_base=" + base}, command...)...)
		cmd.Dir = checkout
		cmd.Env = append(os.Environ(), "PATH="+sealed.Path, "HOME="+sealed.Home)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("bazel %s: %w", strings.Join(command, " "), err)
		}
	}
	return nil
}
