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
	if len(args) != 9 {
		return fmt.Errorf("usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <disk cache> <stand-in disk cache> <contents cache> <vendor> <small vendor>")
	}
	for i, arg := range args {
		if args[i], err = filepath.Abs(arg); err != nil {
			return err
		}
	}
	tree, bazel, listing, modules := args[0], args[1], args[2], args[3]
	disk, diskStandIn, contentsCache, vendor, vendorSmall := args[4], args[5], args[6], args[7], args[8]
	work, err := os.MkdirTemp("", "gazellefill-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	checkout := filepath.Join(work, "tree")
	if err := sealedbazel.Unpack(tree, checkout); err != nil {
		return err
	}
	contents := "--repo_contents_cache=" + contentsCache
	for _, pass := range []struct {
		name    string
		standIn bool
		steps   [][]string
	}{
		{"default", false, [][]string{
			{"build", "--disk_cache=" + disk, contents, "//:gazelle"},
			{"vendor", "--vendor_dir=" + vendor, contents, "//:gazelle"},
			{"vendor", "--vendor_dir=" + vendorSmall, contents, "--repo=@@hermetic_cc_toolchain++toolchains+zig_config", "--repo=@@gazelle++non_module_deps+bazel_gazelle_go_repository_tools"},
			{"clean", "--expunge"},
		}},
		{"standin", true, [][]string{
			{"build", "--disk_cache=" + diskStandIn, "//:gazelle"},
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
	for _, dir := range []string{vendor, vendorSmall} {
		if err := os.Remove(filepath.Join(dir, "bazel-external")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
