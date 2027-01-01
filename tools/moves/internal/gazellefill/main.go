// Command gazellefill fills, for one tree's //:gazelle built by the sealed nested Bazel of its module
// graph, a Bazel disk cache and a vendor directory of the two repositories whose fetch compiles a
// program: hermetic_cc_toolchain's zig_config, its Zig launcher, and Gazelle's
// bazel_gazelle_go_repository_tools, the Go programs that its go_repository runs. The vendor directory
// pins both, so a Bazel given it uses them as they are. It is the action of
// //tools/moves/registry:gazelle_cache.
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

	"github.com/cybermonklabs/legion/tools/moves/internal/sealedbazel"
)

var compiled = []string{
	"@@hermetic_cc_toolchain++toolchains+zig_config",
	"@@gazelle++non_module_deps+bazel_gazelle_go_repository_tools",
}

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
	defer func() { err = errors.Join(err, sealedbazel.RemoveAll(work)) }()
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
	vendoring := []string{"vendor", "--vendor_dir=" + vendor}
	var pins strings.Builder
	for _, repository := range compiled {
		vendoring = append(vendoring, "--repo="+repository)
		fmt.Fprintf(&pins, "pin(%q)\n", repository)
	}
	nested := func(command ...string) error {
		cmd := exec.Command(bazel, append([]string{"--output_base=" + base}, command...)...)
		cmd.Dir = checkout
		cmd.Env = append(os.Environ(), "PATH="+sealed.Path, "HOME="+sealed.Home)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("bazel %s: %w", strings.Join(command, " "), err)
		}
		return nil
	}
	for _, command := range [][]string{
		{"build", "--disk_cache=" + disk, "//:gazelle"},
		vendoring,
		{"clean", "--expunge"},
	} {
		if err := nested(command...); err != nil {
			return errors.Join(err, nested("shutdown"))
		}
	}
	if err := os.Remove(filepath.Join(vendor, "bazel-external")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(filepath.Join(vendor, "VENDOR.bazel"), []byte(pins.String()), 0o644); err != nil {
		return err
	}
	return relink(vendor)
}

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
