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
package summary

// Format names the encoding and the meaning of a Summary. A change to either bumps it, so a summary
// an older analyser wrote is never read as a current one.
const Format = 2

// Summary is the analysis of one package as one test binary compiles it.
//
// Order holds the IDs of the declarations that package initialization sets or runs, in its order:
// the variables with an initializer, then the init functions. Tests are the names of the package's
// top-level test functions, each declared as Path.Name; a method named like one is none.
//
// Whole says why the package joins code in a way that mentions do not show: a //go:linkname, or the
// source files that are not Go, whose names and hashes Others lists. The key of a test whose binary
// links the package then takes every declaration of the binary. The names of cgo's C package need no
// declaration then: Others has the files that hold them.
//
// Unknown says why no test whose binary links the package can have a key; it is empty when the
// package was analysed whole.
type Summary struct {
	Format   int      `json:"format"`
	Path     string   `json:"path"`
	Decls    []Decl   `json:"decls"`
	Order    []string `json:"order,omitempty"`
	Tests    []string `json:"tests,omitempty"`
	TestMain string   `json:"test_main,omitempty"`
	Others   []string `json:"others,omitempty"`
	Whole    string   `json:"whole,omitempty"`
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
// no second reading of Go's rules for them.
//
// Refs are the IDs of the declarations of the repository's own modules that it mentions.
//
// Runs marks code that every test of a binary that links the package runs: an init function, or a
// variable whose initializer is not one of the forms that run nothing.
//
// Writes are the IDs of the package-level variables the declaration's code writes directly: the
// variable, or a field, element or pointee reached from it, is assigned or incremented, has its
// address taken, receives or sends on a channel, is the first argument of delete, clear, close,
// copy or append, or is the receiver of a method whose pointer receiver takes its address. They
// enter no key: they are for the report of tests that share state.
type Decl struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	File   string   `json:"file"`
	Local  string   `json:"local"`
	Refs   []string `json:"refs,omitempty"`
	Runs   bool     `json:"runs,omitempty"`
	Writes []string `json:"writes,omitempty"`
}
