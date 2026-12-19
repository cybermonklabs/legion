package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// schema checks the JSON file -file against the JSON Schema -schema (load.sh checks its rates file
// against rates.schema.json before it starts anything), and fails naming each place it does not
// meet it.
func schema(args []string) error {
	fs := flag.NewFlagSet("schema", flag.ExitOnError)
	schemaPath := fs.String("schema", "", "the JSON Schema")
	file := fs.String("file", "", "the JSON file to check")
	_ = fs.Parse(args)
	abs, err := filepath.Abs(*schemaPath)
	if err != nil {
		return err
	}
	compiled, err := jsonschema.NewCompiler().Compile(abs)
	if err != nil {
		return fmt.Errorf("the schema %s: %w", *schemaPath, err)
	}
	f, err := os.Open(*file)
	if err != nil {
		return err
	}
	defer f.Close()
	inst, err := jsonschema.UnmarshalJSON(f)
	if err != nil {
		return fmt.Errorf("%s: %w", *file, err)
	}
	if err := compiled.Validate(inst); err != nil {
		return fmt.Errorf("%s does not meet %s:\n%v", *file, *schemaPath, err)
	}
	fmt.Printf("schema: %s meets %s\n", *file, *schemaPath)
	return nil
}
