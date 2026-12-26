// Package contractsource summarizes, from the typed SSA of one earlier build, which tables and
// columns the SQL that build can execute depends on.
package contractsource

import (
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

// AnalyzerVersion changes with what a summary means, so a summary of an older analyzer is refused.
const AnalyzerVersion = "contractsource-ssa-v2"

type BuildSelection struct {
	GOOS     string   `json:"goos"`
	GOARCH   string   `json:"goarch"`
	CGO      bool     `json:"cgo"`
	Tags     []string `json:"tags,omitempty"`
	Patterns []string `json:"patterns"`
}

type Inputs struct {
	Revision         string            `json:"revision"`
	SourceDigest     string            `json:"source_digest"`
	DependencyDigest string            `json:"dependency_digest"`
	BuildDigest      string            `json:"build_digest"`
	ClosureDigest    string            `json:"closure_digest"`
	ToolchainDigest  string            `json:"toolchain_digest"`
	GoVersion        string            `json:"go_version"`
	ToolchainEnv     map[string]string `json:"toolchain_env"`
	Analyzer         string            `json:"analyzer"`
	Build            BuildSelection    `json:"build"`
}

type Location struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Function string `json:"function"`
}

type Dependency struct {
	Table      string   `json:"table"`
	Columns    []string `json:"columns,omitempty"`
	AllColumns bool     `json:"all_columns,omitempty"`
}

// Site is one place that executes SQL. Unknown says what of its SQL the analysis could not read:
// a site with an entry there is never evidence that a table or a column is unused. Origins are
// witnesses of where the database handle came from, not proof of which database it reaches.
type Site struct {
	Location     Location     `json:"location"`
	Dependencies []Dependency `json:"dependencies,omitempty"`
	Origins      []string     `json:"origins,omitempty"`
	Unknown      []string     `json:"unknown,omitempty"`
}

type Manifest struct {
	Inputs   Inputs            `json:"inputs"`
	Packages []string          `json:"packages"`
	Sources  []string          `json:"sources"`
	Sites    []Site            `json:"sites"`
	Effects  []PrimitiveEffect `json:"effects,omitempty"`
	Unknown  []string          `json:"unknown,omitempty"`
}

// Program is a loaded tree. SourcePackages are the packages the build selection names; the SSA
// program also holds each dependency whose source this load read.
type Program struct {
	SSA            *ssa.Program
	Packages       []*ssa.Package
	SourcePackages []*packages.Package
	Inputs         Inputs
	Root           string
	SourceFiles    map[string]string
	ToolchainRoot  string
}
