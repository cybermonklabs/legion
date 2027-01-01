// Package summary is the stored analysis of one Go package of the repository's own modules, the
// middle layer of testkeys' cache: the package's top-level declarations, what each one's source is
// and which declarations each one mentions. A test's key is a walk over the summaries of the
// packages linked into its binary, so an unchanged package costs a read of its summary.
//
// One rule decides what a declaration depends on, and it holds for every Go construct: a
// declaration mentions each declaration that go/types resolves one of its identifiers to. The type
// of an expression needs no rule: go/types makes it from the declarations that the expression's
// identifiers name, and whatever named types those have are written in their own source, which the
// walk reaches next. So a conversion, an embedded field, an inferred type argument or a range over
// a function needs no rule either. Only a constant can have a type that its own source does not
// name, when it repeats the expression of the constant before it, so a constant mentions its type.
//
// A type also mentions each of its methods, since code that holds a value of the type can call one
// without naming it: through an interface, a constraint, reflection or a type that embeds this one.
//
// A variable's initializer runs nothing when it is one of a closed list of forms: a constant, nil,
// the name of a function or a function literal, a composite literal of these with constant keys,
// the address of such a literal, a constant or nil converted to a type, new of a type, and make of
// a type without a size. These call nothing, read no variable, write nothing and cannot panic, so
// only a use of the variable can see them. Every other initializer runs before every test.
//
// Some of those forms still give the package an initialization task, which decides when its code
// runs against the other packages' (Summary.Task): the compiler writes an inert initializer into
// the binary's data unless it allocates, which a map literal, new and make do. Such an
// initializer runs no code a test can see, so what it holds stays out of every key but those of
// the tests that use the variable.
package summary

import "github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"

// Format names the encoding and the meaning of a Summary. A change to either bumps it, so a summary
// an older analyser wrote is never read as a current one. Format 6 adds Decl's Sig and SigRefs, and format 9 its Place and Entry. Format 10 adds
// its Blocks, format 11 takes out the subtests and the variables that a declaration writes, and format 12 adds its Reads. Format 13 holds
// also a variable without a name whose first value runs nothing and has a Task, and format 14 the Number of a Place.
const Format = 14

// Summary is the analysis of one package as one test binary compiles it.
//
// Order holds the IDs of the declarations that package initialization sets or runs, in its order:
// the variables with an initializer, then the init functions. Tests are the names of the functions
// that a plain go test runs, each declared as Path.Name: the Test and Fuzz functions, and the
// Example functions that state an output. A method named like one is none.
//
// Task says that the compiler gives the package an initialization record of its own: it has an
// init function with a body, or a variable whose initializer runs or allocates. Go initializes a
// package only after every package it imports that has such a record, and takes at each step the
// one whose linker symbol sorts first, so which packages have a task decides the order in which
// every package's code runs.
//
// Unknown says why no test whose binary links the package can have a key, such as a //go:linkname,
// which joins code in a way that mentions do not show; it is empty when the package was analysed
// whole.
type Summary struct {
	Format   int      `json:"format"`
	Path     string   `json:"path"`
	Decls    []Decl   `json:"decls"`
	Order    []string `json:"order,omitempty"`
	Tests    []string `json:"tests,omitempty"`
	TestMain string   `json:"test_main,omitempty"`
	Task     bool     `json:"task,omitempty"`
	Unknown  string   `json:"unknown,omitempty"`
}

// Decl is one top-level declaration: a function, a method, an init function, a type, a constant or
// a variable.
//
// Local hashes the declaration's source as tokens, with what each identifier resolves to, the
// compiler directives in and before it and in its file outside every declaration, the package's
// name and its language version. Comments, positions and line breaks stay out, and so does what
// gofmt can add or drop: whether a semicolon is written or implied, and a semicolon or comma before
// a closing parenthesis, bracket or brace. A constant is
// hashed by its name, type and value, which are all that a use of it sees. A declaration with a
// //go:embed before it also holds the bytes of every file its package embeds, so the patterns need
// no second reading of Go's rules for them. An example also holds the output its comment states.
//
// Refs are the IDs of the declarations of the repository's own modules that it mentions.
//
// Sig hashes a function's or method's source without its body, and SigRefs are the Refs that this
// part mentions. They are what code that names the function without running it can see of it.
//
// Place is where a function, a method or a variable stands, and Entry says that its own code reads the field Entry of a
// runtime.Frame, from which it can tell where in the machine code of a function a call stands. Neither enters a key: only
// code that asks sees it.
//
// Runs marks code that every test of a binary that links the package runs: an init function, or a
// variable whose initializer is not one of the forms that run nothing.
//
// Blocks says what keeps a variable whose initializer Runs from being one that does nothing but give the variable its value
// (first.go). Where it is empty for such a variable, only a use of the variable can see its initializer. Reads says that the initializer
// takes the value of another variable, which start-up code can write: then it matters which of the two runs first.
//
// Task marks a declaration that gives its package an initialization task (Summary.Task): an init
// function with a body, or a variable whose initializer runs or allocates. Which declarations
// those are is in every key of the binary, and what they hold is not: one of them more or fewer
// can move every package's initialization, and the compiler can leave out the task of a
// declaration it writes into the binary's data instead.
type Decl struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	File    string   `json:"file"`
	Local   string   `json:"local"`
	Refs    []string `json:"refs,omitempty"`
	Sig     string   `json:"sig,omitempty"`
	SigRefs []string `json:"sig_refs,omitempty"`
	Place   *Place   `json:"place,omitempty"`
	Entry   bool     `json:"entry,omitempty"`
	Runs    bool     `json:"runs,omitempty"`
	Blocks  []string `json:"blocks,omitempty"`
	Reads   bool     `json:"reads,omitempty"`
	Task    bool     `json:"task,omitempty"`
}

// Place is what the program itself is told of where a declaration stands (runtime.Caller), so a //line directive moves it.
// File is a name in the package's directory, or an absolute path, and From and To are the declaration's first and last line
// there. They are 0 where a directive takes a part of it into another file. Number is what the compiler makes the names of functions
// of that have none of their own: how many init functions the package has before this one, or how many function literals the
// variables before this one hold. Lines hashes the line of each of its tokens, and Number.
type Place struct {
	File   string `json:"file"`
	From   int    `json:"from"`
	To     int    `json:"to"`
	Number int    `json:"number,omitempty"`
	Lines  string `json:"lines"`
}

// Key hashes what code that is given the place sees of it.
func (p *Place) Key() string {
	if p == nil {
		return ""
	}
	return store.Key("go-place/v1", p.File, p.Lines)
}
