// Command sqlbaseline lists Dispatch SQL and maintains the sqlowner baseline.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/sqlcheck"
	"golang.org/x/tools/go/packages"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "sqlbaseline:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("sqlbaseline", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "../..", "repository root")
	dir := flags.String("baseline-dir", "", "baseline directory (default: under the repository root)")
	init := flags.String("baseline-init", "", "record the first baseline for this rule")
	shrink := flags.Bool("baseline", false, "lower counts and delete obsolete baseline lines")
	add := flags.String("baseline-add-files", "", "add place, dynamic, owner and pgx baseline entries for the files in this list")
	check := flags.Bool("check", false, "check that the baseline has not grown")
	base := flags.String("base", "", "base revision for -check")
	admitPR := flags.Uint("admit-pr", 0, "number of a pull request CI found opened before the lint")
	admitFiles := flags.String("admit-files", "", "file of paths the qualifying pull request adds or changes")
	list := flags.Bool("list", false, "list constant SQL statements")
	if err := flags.Parse(args); err != nil {
		return err
	}
	modes := 0
	for _, selected := range []bool{*init != "", *shrink, *add != "", *check, *list} {
		if selected {
			modes++
		}
	}
	if modes != 1 || *check != (*base != "") || *check && flags.NArg() != 0 {
		return errors.New("choose one of -list, -baseline, -baseline-init <rule>, -baseline-add-files <file>, or -check -base <commit> (without package patterns)")
	}
	if (*admitPR != 0) != (*admitFiles != "") || *admitPR != 0 && !*check {
		return errors.New("-admit-pr and -admit-files must be used together with -check")
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	if *dir == "" {
		*dir = filepath.Join(abs, filepath.FromSlash(tables.BaselineDir))
	}
	if *check {
		paths, err := readPaths(*admitFiles)
		if err != nil {
			return err
		}
		return checkBaseline(ctx, abs, *dir, *base, fileAdmission{pr: *admitPR, files: paths, out: out})
	}
	if *init != "" && !sqlcheck.IsRule(*init) {
		return fmt.Errorf("unknown rule %q", *init)
	}
	var existing baselineFiles
	if !*list {
		existing, err = readFiles(*dir, sqlcheck.IsRule)
		if err != nil {
			return err
		}
		if *init != "" {
			if err := refuseExistingRule(existing, *init); err != nil {
				return err
			}
		}
	}
	var changed map[string]bool
	if *add != "" {
		changed, err = readPaths(*add)
		if err != nil || len(changed) == 0 {
			return err
		}
	}
	return scanPackages(ctx, abs, *dir, flags.Args(), *init, *list, existing, changed, out)
}

func scanPackages(ctx context.Context, root, dir string, patterns []string, init string, list bool, existing baselineFiles, changed map[string]bool, out io.Writer) error {
	scanner, err := sqlcheck.NewScanner(root)
	if err != nil {
		return err
	}
	envoy := filepath.Join(root, "packages", "envoy")
	all := len(patterns) == 0
	if all {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Join(root, filepath.FromSlash(tables.BaselineDir))), tables.LintPackagesFile))
		if err != nil {
			return err
		}
		// Only the list's patterns that cover a package, as dispatch-modules patterns prints them for
		// the lint: a pattern whose root a move left absent gives packages.Load an error package.
		coverage, err := tables.CoverageOf(root, strings.Fields(string(data)))
		if err != nil {
			return err
		}
		for _, pattern := range coverage {
			if pattern.Loads {
				patterns = append(patterns, pattern.Pattern)
			}
		}
		if len(patterns) == 0 {
			return fmt.Errorf("%s names no pattern that covers a Go package", tables.LintPackagesFile)
		}
	}
	pkgs, err := packages.Load(&packages.Config{Context: ctx, Dir: envoy, Mode: packages.LoadSyntax}, patterns...)
	if err != nil {
		return err
	}
	if len(pkgs) == 0 {
		return fmt.Errorf("no Go packages match %v", patterns)
	}
	current := make(baselineFiles)
	repo := os.DirFS(root)
	holders := changedHolders{repo: repo, files: changed}
	var pgxFiles []string
	for _, pkg := range pkgs {
		if changed != nil {
			relevant := false
			for _, file := range pkg.GoFiles {
				name, err := filepath.Rel(root, file)
				if err != nil {
					return err
				}
				if changed[filepath.ToSlash(name)] {
					relevant = true
					break
				}
			}
			if !relevant {
				continue
			}
		}
		if len(pkg.Errors) != 0 {
			return fmt.Errorf("load %s: %v", pkg.PkgPath, pkg.Errors[0])
		}
		result, err := scanner.Scan(pkg.Fset, pkg.Syntax, pkg.TypesInfo, list)
		if err != nil {
			return fmt.Errorf("scan %s: %w", pkg.PkgPath, err)
		}
		if list {
			for _, stmt := range result.Statements {
				name, err := filepath.Rel(root, stmt.Position.Filename)
				if err != nil {
					return err
				}
				if _, err := fmt.Fprintf(out, "%s:%d:%d %s %s %q\n", filepath.ToSlash(name), stmt.Position.Line, stmt.Position.Column, stmt.Holder.Kind, stmt.Holder.Name, stmt.SQL); err != nil {
					return err
				}
			}
			continue
		}
		if result.Package != "" {
			name := result.Package + ".txt"
			baseline := result.Baseline()
			if changed != nil {
				for key, allowance := range baseline {
					belongs, err := holders.contains(name, key)
					if err != nil {
						return err
					}
					old, listed := existing[name][key]
					if !belongs || listed && slices.Equal(old.Writes, allowance.Writes) {
						delete(baseline, key) // Do not increase an existing count or rewrite an existing line.
					}
				}
				for _, file := range pkg.GoFiles {
					rel, err := filepath.Rel(root, file)
					if err != nil {
						return err
					}
					if name := filepath.ToSlash(rel); changed[name] {
						pgxFiles = append(pgxFiles, name)
					}
				}
			}
			current[name] = baseline
		}
	}
	if list {
		return nil
	}
	if changed != nil {
		if err := addPGXExceptions(root, pgxFiles, out); err != nil {
			return err
		}
	}
	if all && changed == nil {
		current[tables.FunctionBaselineFile] = scanner.FunctionBaseline()
	}
	return updateFiles(dir, existing, current, init, all, changed != nil, out)
}
