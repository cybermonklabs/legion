// Command gazellefill fills, for one tree's //:gazelle built by the sealed nested Bazel of its module
// graph, a Bazel disk cache and a vendor directory of hermetic_cc_toolchain's zig_config, whose fetch
// compiles its Zig launcher. It is the action of //tools/moves/registry:gazelle_cache.
//
// Usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <disk cache> <vendor>
package main

import (
	"errors"
	"fmt"
	"io/fs"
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
	if len(args) != 6 {
		return fmt.Errorf("usage: gazellefill <tree.tar> <bazel> <repository-cache listing> <Go module tree> <disk cache> <vendor>")
	}
	for i, arg := range args {
		if args[i], err = filepath.Abs(arg); err != nil {
			return err
		}
	}
	tree, bazel, listing, modules, disk, vendor := args[0], args[1], args[2], args[3], args[4], args[5]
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
	for _, command := range [][]string{
		{"build", "--disk_cache=" + disk, "//:gazelle"},
		{"vendor", "--vendor_dir=" + vendor, "--repo=@@hermetic_cc_toolchain++toolchains+zig_config"},
		{"clean", "--expunge"},
	} {
		cmd := exec.Command(bazel, append([]string{"--output_base=" + base}, command...)...)
		cmd.Dir = checkout
		cmd.Env = append(os.Environ(), "PATH="+sealed.Path, "HOME="+sealed.Home)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("bazel %s: %w", strings.Join(command, " "), err)
		}
	}
	if err := os.Remove(filepath.Join(vendor, "bazel-external")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return relink(vendor)
}

// relink points each symlink under dir that runs through dir's bazel-external link, which named the
// expunged output base, at the same path inside dir, and deletes one whose target dir does not hold:
// Bazel refuses a directory output that holds a dangling symlink.
func relink(dir string) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		target, err := os.Readlink(p)
		if err != nil {
			return err
		}
		_, rest, ok := strings.Cut(target, "bazel-external/")
		if !ok {
			return nil
		}
		if err := os.Remove(p); err != nil {
			return err
		}
		inside := filepath.Join(dir, rest)
		if _, err := os.Stat(inside); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		relative, err := filepath.Rel(filepath.Dir(p), inside)
		if err != nil {
			return err
		}
		return os.Symlink(relative, p)
	})
}
