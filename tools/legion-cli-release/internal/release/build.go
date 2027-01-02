package release

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

type buildOptions struct {
	version, out      string
	targets           []string
	noNotices, noPack bool
}

type program struct {
	name, module, pkg, stamp string
}

func (a *application) buildCommand() *cobra.Command {
	var opts buildOptions
	var cmd *cobra.Command
	cmd = a.command("build --version V --out DIR", "Build the release assets and platform packages", "legion-cli-release build: ", 0, func(ctx context.Context, _ []string) error {
		if !cmd.Flags().Changed("version") || opts.out == "" {
			return usage("usage: legion-cli-release build --version V --out DIR [--target GOOS/GOARCH]... [--no-notices] [--no-pack]")
		}
		list, err := a.loadList()
		if err != nil {
			return err
		}
		return a.build(ctx, list, opts)
	})
	cmd.Flags().StringVar(&opts.version, "version", "", "version to stamp (empty builds an unstamped package)")
	cmd.Flags().StringVar(&opts.out, "out", "", "output directory")
	cmd.Flags().StringArrayVar(&opts.targets, "target", nil, "Go target (repeatable, defaults to all listed targets)")
	cmd.Flags().BoolVar(&opts.noNotices, "no-notices", false, "skip third-party notices")
	cmd.Flags().BoolVar(&opts.noPack, "no-pack", false, "write the unpacked npm packages only")
	return cmd
}

func (a *application) build(ctx context.Context, list releaseList, opts buildOptions) error {
	names := list.names()
	if len(names) == 0 {
		return usage("%s lists no binaries", listFile)
	}
	if len(opts.targets) == 0 {
		opts.targets = slices.Sorted(maps.Keys(list.targets))
	}
	if len(opts.targets) == 0 {
		return usage("%s lists no targets", listFile)
	}
	var targets []target
	for _, name := range opts.targets {
		platform, err := list.configuredTarget(name)
		if err != nil {
			return err
		}
		if !slices.Contains(targets, platform) {
			targets = append(targets, platform)
		}
	}
	root, err := filepath.EvalSymlinks(a.repo)
	if err != nil {
		return err
	}
	programs := make([]program, 0, len(names))
	for _, name := range names {
		entry := list.binaries[name]
		module, pkg, err := goPackage(root, *entry.Package)
		if err != nil {
			return err
		}
		programs = append(programs, program{name, module, pkg, *entry.Stamp})
	}
	if !opts.noPack {
		if err := a.checkBunVersion(ctx); err != nil {
			return err
		}
	}
	out, err := filepath.Abs(opts.out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	work, err := os.MkdirTemp(out, ".legion-cli.")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	assets := filepath.Join(work, "assets")
	if !opts.noPack {
		if err := os.Mkdir(assets, 0o755); err != nil {
			return err
		}
	}
	for _, platform := range targets {
		if err := a.buildTarget(ctx, opts, work, platform, programs, names); err != nil {
			return err
		}
	}
	if !opts.noPack {
		entries, err := os.ReadDir(assets)
		if err != nil {
			return err
		}
		var contents strings.Builder
		for _, entry := range entries {
			sum, err := checksum(filepath.Join(assets, entry.Name()))
			if err != nil {
				return err
			}
			fmt.Fprintf(&contents, "%s  %s\n", sum, entry.Name())
		}
		if err := os.WriteFile(filepath.Join(assets, sha256sums), []byte(contents.String()), 0o644); err != nil {
			return err
		}
		if err := replaceOutputDir(assets, filepath.Join(out, "assets")); err != nil {
			return err
		}
	}
	return replaceOutputDir(filepath.Join(work, "npm"), filepath.Join(out, "npm"))
}

func goPackage(root, pkg string) (string, string, error) {
	if !filepath.IsLocal(pkg) {
		return "", "", usage("%s is not in a Go module in %s", pkg, root)
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, pkg))
	if err != nil {
		return "", "", usage("%v", err)
	}
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", usage("%s is not in a Go module in %s", pkg, root)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", "", usage("%s is not a Go package directory", pkg)
	}
	for module := dir; ; module = filepath.Dir(module) {
		info, err := os.Stat(filepath.Join(module, "go.mod"))
		if err == nil && info.Mode().IsRegular() {
			pkg, err := filepath.Rel(module, dir)
			if err != nil {
				return "", "", err
			}
			if pkg != "." {
				pkg = "./" + filepath.ToSlash(pkg)
			}
			return module, pkg, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		if module == root {
			break
		}
	}
	return "", "", usage("%s is not in a Go module", pkg)
}

func (a *application) checkBunVersion(ctx context.Context) error {
	version, err := a.runner.Run(ctx, "", nil, "bun", "--version")
	if err != nil {
		return err
	}
	actual := strings.TrimRight(string(version), "\n")
	data, err := os.ReadFile(filepath.Join(a.repo, ".bun-version"))
	if err != nil {
		return err
	}
	pinned := strings.TrimRight(string(data), "\n")
	if actual != pinned {
		return usage("bun %s is installed, use bun %s to pack the packages", actual, pinned)
	}
	return nil
}

type packageMetadata struct {
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	License     string            `json:"license"`
	Repository  map[string]string `json:"repository"`
	OS          []string          `json:"os"`
	CPU         []string          `json:"cpu"`
	Files       []string          `json:"files"`
}

func (a *application) buildTarget(ctx context.Context, opts buildOptions, work string, platform target, programs []program, names []string) error {
	pkg := filepath.Join(work, "npm", platform.pkg())
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0o755); err != nil {
		return err
	}
	nameList := strings.Join(names, ", ")
	if _, err := fmt.Fprintf(a.stdout, "Building %s (%s)\n", platform, nameList); err != nil {
		return err
	}
	env := []string{"CGO_ENABLED=0", "GOOS=" + platform.OS, "GOARCH=" + platform.Arch, "GOWORK=off"}
	modules := make(map[string][]string)
	for _, p := range programs {
		bin := filepath.Join(pkg, "bin", p.name)
		ldflags := "-s -w"
		if opts.version != "" {
			ldflags += " -X " + p.stamp + "=" + opts.version
		}
		args := []string{"build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", bin, p.pkg}
		out, err := a.runner.Run(ctx, p.module, env, "go", args...)
		if err != nil {
			return err
		}
		if _, err := a.stdout.Write(out); err != nil {
			return err
		}
		if err := os.Chmod(bin, 0o755); err != nil {
			return err
		}
		modules[p.module] = append(modules[p.module], p.pkg)
	}
	version := opts.version
	if version == "" {
		version = "0.0.0-dev"
	}
	meta := packageMetadata{
		Name: "@sjawhar/" + platform.pkg(), Version: version, License: "Apache-2.0",
		Description: fmt.Sprintf("Legion CLI binaries for %s/%s: %s", platform.OS, platform.cpu(), nameList),
		Repository:  map[string]string{"type": "git", "url": "https://github.com/" + repository()},
		OS:          []string{platform.OS}, CPU: []string{platform.cpu()}, Files: []string{"bin", "THIRD_PARTY_NOTICES"},
	}
	if err := writeJSON(filepath.Join(pkg, "package.json"), meta, "  "); err != nil {
		return err
	}
	readme := fmt.Sprintf("# Legion CLI for %s/%s\n\nThis package supplies %s in `bin/`.\n", platform.OS, platform.cpu(), nameList)
	if err := os.WriteFile(filepath.Join(pkg, "README.md"), []byte(readme), 0o644); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(a.repo, "LICENSE"), filepath.Join(pkg, "LICENSE"), 0o644); err != nil {
		return err
	}
	if !opts.noNotices {
		if err := a.buildNotices(ctx, pkg, work, env, modules); err != nil {
			return err
		}
	}
	if opts.noPack {
		return nil
	}
	assets := filepath.Join(work, "assets")
	if err := writeReleaseArchive(filepath.Join(assets, platform.archive()), pkg, names, !opts.noNotices); err != nil {
		return err
	}
	out, err := a.runner.Run(ctx, pkg, nil, "bun", "pm", "pack", "--ignore-scripts", "--quiet", "--destination", assets)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(assets, platform.npmArchive(version))); err != nil {
		return err
	}
	_, err = a.stdout.Write(out)
	return err
}

func (a *application) buildNotices(ctx context.Context, pkg, work string, env []string, modules map[string][]string) (err error) {
	const name = "THIRD_PARTY_NOTICES"
	file, err := os.Create(filepath.Join(pkg, name))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	temp := filepath.Join(work, name)
	for _, module := range slices.Sorted(maps.Keys(modules)) {
		args := append([]string{temp}, modules[module]...)
		out, err := a.runner.Run(ctx, module, env, filepath.Join(a.repo, "scripts/go-third-party-notices.sh"), args...)
		if err != nil {
			return err
		}
		if _, err := a.stdout.Write(out); err != nil {
			return err
		}
		notices, err := os.ReadFile(temp)
		if err != nil {
			return err
		}
		if _, err := file.Write(notices); err != nil {
			return err
		}
	}
	return nil
}

func replaceOutputDir(from, to string) error {
	if err := os.RemoveAll(to); err != nil {
		return err
	}
	return os.Rename(from, to)
}
