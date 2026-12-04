package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("tables", flag.ContinueOnError)
	lintPackages := flags.Bool("lint-packages", false, "write lint-packages.txt from the module notes")
	update := flags.Bool("update", false, "update generated fields in existing table records")
	create := flags.Bool("new", false, "write missing table records with owner: TODO")
	builtins := flags.String("builtins", "", "write the PostgreSQL and extension function inventory to this file")
	migrate := flags.Bool("migrate", false, "apply Dispatch migrations before -new, -update, or -builtins")
	dsn := flags.String("dsn", "", "connection string for the database")
	records := flags.String("records-dir", "internal/dispatch/tables/records", "table records directory")
	owners := flags.String("owners-dir", "internal/dispatch/tables/owners", "function owners directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	modes := 0
	for _, selected := range []bool{*lintPackages, *create, *update, *builtins != ""} {
		if selected {
			modes++
		}
	}
	if modes != 1 {
		return errors.New("specify exactly one of -lint-packages, -new, -update, or -builtins")
	}
	if *lintPackages {
		if *migrate {
			return errors.New("-migrate requires -new, -update, or -builtins")
		}
		return writeLintPackages(ctx)
	}
	if *dsn == "" {
		return errors.New("-new, -update, and -builtins require -dsn")
	}
	if *migrate {
		if err := migrateDatabase(ctx, *dsn); err != nil {
			return err
		}
	}
	if *builtins != "" {
		return writeBuiltins(ctx, *dsn, *builtins)
	}
	return writeRecords(ctx, *dsn, *records, *owners, *create)
}

func migrateDatabase(ctx context.Context, dsn string) error {
	database, err := store.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open database for migration: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate database: %w", err)
	}
	return nil
}

func writeLintPackages(ctx context.Context) error {
	patterns, err := tables.LintPackages(ctx, "../..")
	if err != nil {
		return err
	}
	output := filepath.Join("../..", filepath.Dir(tables.BaselineDir), tables.LintPackagesFile)
	return os.WriteFile(output, []byte(strings.Join(patterns, "\n")+"\n"), 0o644)
}

func writeBuiltins(ctx context.Context, dsn, path string) error {
	functions, err := catalogstore.ReadBuiltinFunctionsFromDSN(ctx, dsn)
	if err != nil {
		return err
	}
	if len(functions) == 0 {
		return errors.New("the catalog returned no built-in functions")
	}
	reasons := make(map[sqltree.FunctionName]string)
	if previous, err := os.ReadFile(path); err == nil {
		entries, err := sqltree.ParseBuiltinInventory(string(previous))
		if err != nil {
			return fmt.Errorf("read reasons from %s: %w", path, err)
		}
		for _, entry := range entries {
			if entry.Reason != "" {
				reasons[entry.FunctionName] = entry.Reason
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	text := catalogstore.FormatBuiltinFunctions(functions, reasons)
	if _, err := sqltree.ParseBuiltinInventory(text); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func writeRecords(ctx context.Context, dsn, recordsDir, ownersDir string, create bool) error {
	owners, err := tables.ReadFunctionOwners(os.DirFS(ownersDir))
	if err != nil {
		return err
	}
	files, err := os.ReadDir(recordsDir)
	if err != nil {
		return err
	}
	existing := make(map[string]bool, len(files))
	for _, file := range files {
		if name, ok := strings.CutSuffix(file.Name(), ".yaml"); ok && !file.IsDir() {
			existing[name] = true
		}
	}
	schema, err := catalogstore.ReadSchemaFromDSN(ctx, dsn)
	if err != nil {
		return err
	}
	type change struct {
		table   string
		derived tables.Derived
	}
	var changes []change
	for _, table := range schema.Tables {
		hadRecord := existing[table.Name]
		delete(existing, table.Name)
		if hadRecord == create {
			continue
		}
		derived, err := schema.Derived(table.Name, owners, create)
		if err != nil {
			return err
		}
		changes = append(changes, change{table.Name, derived})
	}
	if !create {
		for _, file := range files {
			if name, ok := strings.CutSuffix(file.Name(), ".yaml"); ok && existing[name] {
				return fmt.Errorf("record %s has no table in the migrated database", file.Name())
			}
		}
	}
	for _, change := range changes {
		if err := tables.WriteDerived(recordsDir, change.table, change.derived, create); err != nil {
			return err
		}
	}
	return nil
}
