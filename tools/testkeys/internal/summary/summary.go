// Package summary is the stored analysis of one Go package, the middle layer of testkeys' cache:
// what each top-level declaration of the package is, what it references, what it may call through
// an interface and which types it puts in interfaces. A test's key is a walk over the summaries of
// the packages linked into its binary, so an unchanged package costs a read of its summary.
package summary

// Format names the encoding and the meaning of a Summary. A change to either bumps it, so a summary
// an older analyser wrote is never read as a current one.
const Format = 1

// Summary is the analysis of one package as one test binary compiles it.
//
// Files are the Go files the package compiles, in the order the compiler takes them. Init holds the
// IDs of the declarations that run when the package initializes, in the order they run: variable
// initializers that can do more than build a value, then init functions. Tests are the package's
// test functions with their subtests that have a constant name. Unknown says why no test whose
// binary links the package can be keyed, such as Go files that only a cgo build compiles; it is
// empty when the package was analysed whole.
type Summary struct {
	Format   int      `json:"format"`
	Path     string   `json:"path"`
	Name     string   `json:"name"`
	Std      bool     `json:"std,omitempty"`
	Files    []string `json:"files"`
	Decls    []Decl   `json:"decls"`
	Init     []string `json:"init,omitempty"`
	Tests    []Test   `json:"tests,omitempty"`
	TestMain string   `json:"test_main,omitempty"`
	Unknown  string   `json:"unknown,omitempty"`
}

// Decl is one top-level declaration, or one part of a test function.
//
// Local hashes the declaration's syntax without comments or positions, with the compiler
// directives that apply to it and the bytes of the files it embeds. A local variable is hashed by
// the order in which the walk first meets it, so a rename leaves the hash as it was; a subtest
// numbers its own locals and names the variables of the code around it, so an edit to one subtest
// leaves its siblings' hashes as they were.
//
// Refs are the IDs of the declarations it names: calls, values and types alike. Dyn are the method
// names it may call through an interface or a type parameter; an unexported name is qualified by
// its package path, as Go matches it. Iface are the IDs of the named types whose values it may put
// in an interface or pass as a type argument.
//
// A type declaration also has Elems, the named types its values hold (fields, elements,
// signatures), and MethodSet, a hash of the names and signatures of its methods, which decide the
// interfaces it satisfies. A method has Recv, its receiver's type declaration, Method, the name a
// dynamic call matches, and Elems, the named types of its signature, which a call through
// reflection reaches.
//
// Writes are the IDs of the package-level variables the declaration's code writes directly: the
// variable, or a field, element or pointee reached from it, is assigned or incremented, has its
// address taken, receives or sends on a channel, is the first argument of delete, clear, close,
// copy or append, or is the receiver of a method whose pointer receiver takes its address. For a
// variable, only the code of the function literals in its initializer counts, as the rest of it
// runs at init.
//
// The declaration $files hashes the package's other source files, and refers to what its assembly
// names: the package's own symbols, the symbols of other packages outside the standard library
// (whose code the Go version, a setting of every key, decides), and, when it includes go_asm.h,
// the package's types and constants. In a package that compiles cgo files, whose other files then
// hold those cgo files whole with their C preambles, $files and every declaration refer to each
// other, so a test that reaches any part of the package reaches all of it.
//
// Always marks a declaration that runs in every binary that links the package. Provides names the
// declarations whose body this one is, through //go:linkname.
type Decl struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	File      string   `json:"file,omitempty"`
	Local     string   `json:"local"`
	Refs      []string `json:"refs,omitempty"`
	Dyn       []string `json:"dyn,omitempty"`
	Iface     []string `json:"iface,omitempty"`
	Writes    []string `json:"writes,omitempty"`
	Elems     []string `json:"elems,omitempty"`
	MethodSet string   `json:"method_set,omitempty"`
	Recv      string   `json:"recv,omitempty"`
	Method    string   `json:"method,omitempty"`
	Always    bool     `json:"always,omitempty"`
	Provides  []string `json:"provides,omitempty"`
}

// Test is a test function or a subtest with a constant name. A node with subtests has two
// declarations: ID, which reaches its subtests, and ID+OwnSuffix, its own code alone, which each of
// its subtests runs too.
type Test struct {
	Name     string `json:"name"`
	ID       string `json:"id"`
	Subtests []Test `json:"subtests,omitempty"`
}

// OwnSuffix ends the ID of the declaration that holds a test's own code without its subtests.
const OwnSuffix = "#own"
