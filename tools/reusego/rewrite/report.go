package main

import "encoding/json"

// Report is what one run of the rewriter did and what it left alone, in the order of its sources.
type Report struct {
	ImportPath    string          `json:"importPath"`
	Var           string          `json:"var"`
	Packages      []PackageReport `json:"packages"`
	Skipped       []SkipReport    `json:"skipped,omitempty"`
	Unintercepted []RunReport     `json:"unintercepted,omitempty"`
}

// PackageReport is one package the run holds a source of, and the table its generated file
// registers.
type PackageReport struct {
	ImportPath string       `json:"importPath"`
	Name       string       `json:"name"`
	File       string       `json:"file"`
	Decls      []DeclReport `json:"decls,omitempty"`
}

// DeclReport is one function, or one variable whose initializer holds a function literal, that marks
// itself when code written in it runs: its index in its package's table, its identity and its
// DeclHash.
type DeclReport struct {
	Index int    `json:"index"`
	ID    string `json:"id"`
	Hash  string `json:"hash"`
	File  string `json:"file"`
	Line  int    `json:"line"`
	// Unseen is the kinds of operation its body makes that Go's test logger does not report
	// (unseen.go), sorted, and empty where it makes none. A shared set-up span must claim each
	// such declaration that ran in it.
	Unseen []string `json:"unseen,omitempty"`
}

// SkipReport is one declaration, or with no Name one whole file, that runs without a trace in the
// record. The reason "example" is the exception: an example marks its own declaration, but it takes
// no testing value to start a record from, so its marks belong to no test.
// ID is its identity as a mark would name it, where it has one.
type SkipReport struct {
	Name   string `json:"name,omitempty"`
	ID     string `json:"id,omitempty"`
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Reason string `json:"reason"`
}

// RunReport is one use of Run that registers a subtest, or may, and that the rewriter left alone.
// What such a subtest executes is recorded for the test around it.
type RunReport struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Call   string `json:"call"`
	Reason string `json:"reason"`
}

func (r *Report) encode() ([]byte, error) {
	data, err := json.MarshalIndent(r, "", "  ")
	return append(data, '\n'), err
}
