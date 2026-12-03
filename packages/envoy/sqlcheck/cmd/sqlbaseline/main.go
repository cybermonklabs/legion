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
	check := flags.Bool("check", false, "check that the baseline has not grown")
	base := flags.String("base", "", "base revision for -check")
	list := flags.Bool("list", false, "list constant SQL statements")
	if err := flags.Parse(args); err != nil {
		return err
	}
	modes := 0
	for _, selected := range []bool{*init != "", *shrink, *check, *list} {
		if selected {
			modes++
		}
	}
	if modes != 1 || *check != (*base != "") || *check && flags.NArg() != 0 {
		return errors.New("choose one of -list, -baseline, -baseline-init <rule>, or -check -base <commit> (without package patterns)")
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	if *dir == "" {
		*dir = filepath.Join(abs, filepath.FromSlash(tables.BaselineDir))
	}
	if *check {
		return checkBaseline(ctx, abs, *dir, *base)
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
	return scanPackages(ctx, abs, *dir, flags.Args(), *init, *list, existing, out)
}

func scanPackages(ctx context.Context, root, dir string, patterns []string, init string, list bool, existing baselineFiles, out io.Writer) error {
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
		patterns = strings.Fields(string(data))
		if len(patterns) == 0 {
			return fmt.Errorf("%s names no Go packages", tables.LintPackagesFile)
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
	for _, pkg := range pkgs {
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
			current[result.Package+".txt"] = result.Baseline()
		}
	}
	if list {
		return nil
	}
	if all {
		current[tables.FunctionBaselineFile] = scanner.FunctionBaseline()
	}
	return updateFiles(dir, existing, current, init, all, out)
}
