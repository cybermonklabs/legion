// Package specpush stores the spec files of each spec source at each push and compares them with
// the approved spec (C1 of the work-units plan, R2: "Dispatch compares the files at each push of a
// change, and shows the answer to the reviewer of the change").
package specpush

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Dir is the directory of a repository that holds its spec files.
const Dir = ".dispatch/spec"

// ErrNoComparison is a read of a commit that Dispatch has no push of for the spec source.
var ErrNoComparison = errors.New("specpush: no push of the commit to the spec source")

// Comparer stores the spec files of a spec source at each push of it.
type Comparer struct {
	database *store.Store
	github   *githubapp.Client
}

// NewComparer is the comparer that reads GitHub through github and writes database.
func NewComparer(database *store.Store, github *githubapp.Client) *Comparer {
	return &Comparer{database: database, github: github}
}

// SpecPushed stores the spec files of a push of branch to repo at after.
func (c *Comparer) SpecPushed(ctx context.Context, repo, branch, after string) error {
	return nil
}

// Comparison is the comparison of the spec files of one commit with the approved spec.
type Comparison struct {
	Project, Repo, Commit, Branch, Base string
	Unparsed                            []specgraph.Problem
	Problems                            []specgraph.Problem
	NotCurrent                          []NotCurrent
	Removed                             []string
	Written                             []string
}

// NotCurrent is one node of the current approved spec that the files do not hold at its current
// text.
type NotCurrent struct {
	Kind, ID      string
	Held, Current int
}

// Passes is whether the comparison passes.
func (c Comparison) Passes() bool { return false }

// Read is the comparison of the spec files of commit with the approved spec of repo in project.
func Read(ctx context.Context, q graphstore.Queryer, project, repo, commit string) (Comparison, error) {
	return Comparison{}, ErrNoComparison
}
