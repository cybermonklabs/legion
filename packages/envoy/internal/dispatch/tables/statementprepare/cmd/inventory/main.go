// Command inventory extracts the whole production SQL census for preparation tests.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"go/token"
	"io"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqllint"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"github.com/sjawhar/envoy/internal/dispatch/tables/statementprepare"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "statement inventory:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stderr io.Writer) error {
	flags := flag.NewFlagSet("inventory", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "repository root containing all production source inputs")
	output := flags.String("out", "", "output path for the complete preparation inventory")
	exports := flags.String("exports", "", "compiler export manifest for the production source inputs")
	srcdir := flags.String("srcdir", "", "directory containing paths from the compiler export manifest")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *root == "" || *output == "" || flags.NArg() != 0 || (*exports == "") != (*srcdir == "") {
		return errors.New("usage: inventory -root <repository> -out <manifest> [-exports <compiler manifest> -srcdir <archive root>]")
	}
	absoluteRoot, err := filepath.Abs(*root)
	if err != nil {
		return fmt.Errorf("resolve repository root: %w", err)
	}
	var census *sqllint.Census
	if *exports == "" {
		census, err = sqllint.Load(ctx, absoluteRoot)
	} else {
		fset := token.NewFileSet()
		imports, importErr := sqlsites.ExportImporter(*srcdir, *exports, fset)
		if importErr != nil {
			return fmt.Errorf("read compiler exports: %w", importErr)
		}
		census, err = sqllint.LoadWithImporter(absoluteRoot, fset, imports)
	}
	if err != nil {
		return err
	}
	manifest, err := statementprepare.ManifestOf(census)
	if err != nil {
		return err
	}
	file, err := os.Create(*output)
	if err != nil {
		return fmt.Errorf("create statement inventory: %w", err)
	}
	encodeErr := manifest.Encode(file)
	closeErr := file.Close()
	if err := errors.Join(encodeErr, closeErr); err != nil {
		return fmt.Errorf("write statement inventory: %w", err)
	}
	for _, count := range manifest.Counts() {
		fmt.Fprintf(stderr, "module=%s static=%d unresolved=%d unsupported=%d\n", count.Module, count.Static, count.Unresolved, count.Unsupported)
	}
	fmt.Fprintf(stderr, "whole_scope modules=%d files=%d sites=%d\n", len(manifest.Modules), len(manifest.Files), len(manifest.Sites))
	return nil
}
