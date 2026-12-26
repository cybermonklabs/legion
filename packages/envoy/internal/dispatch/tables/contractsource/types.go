// Package contractsource summarizes the execution dependencies of one historical Go build.
package contractsource

import (
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

const AnalyzerVersion = "contractsource-execution-v3"

type BuildSelection struct {
	GOOS string `json:"goos"`
	GOARCH string `json:"goarch"`
	CGO bool `json:"cgo"`
	Tags []string `json:"tags,omitempty"`
	Patterns []string `json:"patterns"`
}

type Inputs struct {
	Revision string `json:"revision"`
	SourceDigest string `json:"source_digest"`
	DependencyDigest string `json:"dependency_digest"`
	BuildDigest string `json:"build_digest"`
	ClosureDigest string `json:"closure_digest"`
	ToolchainDigest string `json:"toolchain_digest"`
	GoVersion string `json:"go_version"`
	ToolchainEnv map[string]string `json:"toolchain_env"`
	Analyzer string `json:"analyzer"`
	Build BuildSelection `json:"build"`
}

type Location struct {
	File string `json:"file"`
	Line int `json:"line"`
	Function string `json:"function"`
}

type Dependency struct {
	Table string `json:"table"`
	Columns []string `json:"columns,omitempty"`
	AllColumns bool `json:"all_columns,omitempty"`
}

// Site retains unresolved execution effects as well as positively established dependencies.
type Site struct {
	Key InventoryKey `json:"key"`
	Location Location `json:"location"`
	Dependencies []Dependency `json:"dependencies,omitempty"`
	Origins []string `json:"origins,omitempty"`
	SeedMarks []string `json:"seed_marks,omitempty"`
	Unknown []string `json:"unknown,omitempty"`
}

type Manifest struct {
	Inputs Inputs `json:"inputs"`
	API string `json:"api"`
	Files map[string]string `json:"files"`
	Accounting []InventoryKey `json:"accounting"`
	Packages []string `json:"packages"`
	Sources []string `json:"sources"`
	Sites []Site `json:"sites"`
	Unknown []string `json:"unknown,omitempty"`
}

// PrimitiveFunction is the compiler identity of a declaration, including its receiver.
type PrimitiveFunction struct {
	Package string `json:"package"`
	Receiver string `json:"receiver,omitempty"`
	Name string `json:"name"`
}

type Program struct {
	SSA *ssa.Program
	Packages []*ssa.Package
	SourcePackages []*packages.Package
	Inputs Inputs
	Root string
	SourceFiles map[string]string
	ToolchainRoot string
}
