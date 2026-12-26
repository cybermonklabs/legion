// Package contractsource records the typed SQL executions of one historical Go build, bound to
// its exact sources, dependencies, toolchain and supported driver API.
package contractsource

import (
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

const AnalyzerVersion = "contractsource-execution-v5"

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

// Dependency records relation and column uses proved from a symbolic SQL fragment.
type Dependency struct {
	Table      string   `json:"table"`
	Columns    []string `json:"columns,omitempty"`
	AllColumns bool     `json:"all_columns,omitempty"`
}

// Site records one SQL-capable execution. Statements and Dependencies jointly describe its
// possible uses; Unknown means that account is incomplete. A site with neither is still counted.
type Site struct {
	Key          InventoryKey `json:"key"`
	Location     Location     `json:"location"`
	Statements   []string     `json:"statements,omitempty"`
	Dependencies []Dependency `json:"dependencies,omitempty"`
	Unknown      []string     `json:"unknown,omitempty"`
}

type Manifest struct {
	Inputs          Inputs            `json:"inputs"`
	API             string            `json:"api"`
	Files           map[string]string `json:"files"`
	RepositoryFiles map[string]string `json:"repository_files"`
	Accounting      []InventoryKey    `json:"accounting"`
	Executions      []InventoryKey    `json:"executions"`
	Packages        []string          `json:"packages"`
	Sources         []string          `json:"sources"`
	Sites           []Site            `json:"sites"`
	Unknown         []string          `json:"unknown,omitempty"`
}

// PrimitiveFunction is the compiler identity of a declaration, including its receiver.
type PrimitiveFunction struct {
	Package  string `json:"package"`
	Receiver string `json:"receiver,omitempty"`
	Name     string `json:"name"`
}

type Program struct {
	SSA            *ssa.Program
	Packages       []*ssa.Package
	SourcePackages []*packages.Package
	Inputs         Inputs
	Root           string
	SourceFiles    map[string]string
	ToolchainRoot  string
}
