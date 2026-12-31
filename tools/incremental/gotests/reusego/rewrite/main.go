// Command rewrite rewrites one Go package's sources so that a run records the declarations it
// executed.
//
// Each body of a function, a method or a function literal gets a first statement that marks the
// top-level declaration it is written in: the function, or the variable whose initializer holds the
// literal. Go holds statements nowhere else, so what carries no mark is known and counted: the
// declarations of a cgo file and its C code, a function with no body, which another language or
// another package holds, and a function under a directive that limits what its body may do or that
// a //go:linkname of the package names. Each package gets a generated file that registers the table
// the marks index and that count, and each test, fuzz target and subtest gets a record of its own.
//
// A literal belongs to the declaration it is written in and not to whatever calls it, because a test
// can run a literal that another test, or the start of the process, left in a variable. Only a
// variable's initializer holds one at the top level that can ever run: the compiler works out what a
// constant or a type holds and runs none of it. Where one call gives several variables their
// values, its literals belong to the first of them.
//
// What a variable's initializer runs outside a literal runs once, before any test, and no mark
// says so. It is part of how the process starts, which every test depends on alike, and not of
// what one test ran.
//
// An identity names a declaration wherever a run of it is read: the import path and the name, with
// the receiver's type for a method. An init function and a variable named _ have the file and
// their place among their kind there in place of a name. A function named _ has no identity and no
// place in the count, because nothing can call it.
//
// The caller compiles the generated files before the rewritten ones. Go initializes a package's
// variables in declaration order, save where one refers to another. It follows a reference through
// a function, but not through a method called on an interface value: a variable whose initializer
// runs instrumented code only that way is initialized after the registration only because the
// registration is declared first.
//
// The rewriter reads no package but the one it rewrites. It takes over a call of Run only where
// these sources show the receiver to be a *testing.T, because a call taken over wrongly breaks the
// build, while one left alone only gives the subtest's record to the test around it.
//
// Every insertion is on a line the source already has, so each directive keeps its place and each
// line its number.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = "usage: rewrite -importpath <base import path> -var <suffix> -out <dir> [-external] <src.go>..."

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("rewrite", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, usage) }
	var o Options
	flags.StringVar(&o.ImportPath, "importpath", "", "the import path of the package")
	flags.StringVar(&o.Hook, "hook", hookPath, "the import path of the package the marks go to")
	flags.StringVar(&o.Var, "var", "", "the suffix of the registration variable and the generated files")
	flags.StringVar(&o.Out, "out", "", "the directory to write to")
	flags.BoolVar(&o.External, "external", false, "write the registration of the external test package too")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	o.Files = flags.Args()
	if o.ImportPath == "" || o.Var == "" || o.Out == "" || len(o.Files) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := Rewrite(o); err != nil {
		fmt.Fprintf(stderr, "rewrite: %v\n", err)
		return 1
	}
	return 0
}
