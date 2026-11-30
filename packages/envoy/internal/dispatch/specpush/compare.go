package specpush

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/specstore"
)

// Comparison is the comparison of the spec files of one commit pushed to a spec source with the
// approved spec of the source, as it is at the read (R2):
//
//   - Branch is the branch the commit was first pushed to, and Base the commit the change is
//     compared from (SpecPushed);
//   - Unparsed is each problem of specgraph.Parse in the files that can lose or change a node
//     (an Effect other than specgraph.KeepsEachNode). With one, the tree misses a text the files
//     hold, so no comparison is made and every other list is empty;
//   - Problems is each node of the files in a text that the approved spec never held
//     (specgraph.Compare), with its file, line, rule and detail;
//   - NotCurrent is each node of the current approved spec that the files do not hold at its
//     current text: not at all (Held 0), or at an earlier approved version;
//   - Removed is each node the files hold in a text of a node that the approved spec removed;
//   - Written is each statement the change writes: those whose text, parent, relations or checks
//     differ between the files at Base and at the commit (specgraph.Changes), less those the
//     change removes from the files.
//
// The comparison passes exactly when Unparsed and Problems are empty. A file path is its path in
// the repository.
type Comparison struct {
	Project, Repo, Commit, Branch, Base string
	Unparsed                            []specgraph.Problem
	Problems                            []specgraph.Problem
	NotCurrent                          []NotCurrent
	Removed                             []string
	Written                             []string
}

// NotCurrent is one node of the current approved spec that the files do not hold at its current
// text: its kind (statement, check, component or interface), its id, the approved version the files
// hold (0 for none) and the current one.
type NotCurrent struct {
	Kind, ID      string
	Held, Current int
}

// Passes is whether the files hold only texts that the approved spec held, and parse.
func (c Comparison) Passes() bool { return len(c.Unparsed) == 0 && len(c.Problems) == 0 }

// Read is the comparison of the spec files of commit, as SpecPushed stored them for the spec source
// repo of project, with the approved spec of that source as it is now. A commit Dispatch holds no
// push of is ErrNoComparison; a push whose snapshot or blob is missing is an error too, never the
// empty tree.
func Read(ctx context.Context, q graphstore.Queryer, project, repo, commit string) (Comparison, error) {
	repo = strings.ToLower(repo)
	c := Comparison{Project: project, Repo: repo, Commit: commit}
	err := q.QueryRow(ctx, `select branch, base_sha from spec_pushes where project_key = $1 and repo = $2 and commit_sha = $3`,
		project, repo, commit).Scan(&c.Branch, &c.Base)
	if errors.Is(err, pgx.ErrNoRows) {
		return Comparison{}, fmt.Errorf("%w: %s of %s in %s", ErrNoComparison, commit, repo, project)
	}
	if err != nil {
		return Comparison{}, fmt.Errorf("specpush: read the push of %s of %s: %w", commit, repo, err)
	}
	head, err := snapshotFiles(ctx, q, repo, commit)
	if err != nil {
		return Comparison{}, err
	}
	base, err := snapshotFiles(ctx, q, repo, c.Base)
	if err != nil {
		return Comparison{}, err
	}
	headTree, problems := specgraph.Parse(head)
	if c.Unparsed = slices.DeleteFunc(problems, func(p specgraph.Problem) bool { return p.Effect == specgraph.KeepsEachNode }); len(c.Unparsed) > 0 {
		return c, nil
	}
	approved, err := specstore.Approved(ctx, q, project, repo)
	if err != nil {
		return Comparison{}, err
	}
	compared := specgraph.Compare(headTree, approved)
	c.Problems, c.Removed = compared.Problems, compared.Removed
	current, _ := approved.Current() // specstore.Approved refused every version a problem here would name
	c.NotCurrent = notCurrent(current, compared, approved)
	// A base whose files do not parse reads as a tree that misses a node, so its statements read
	// as written by the change: more statements whose checks the change answers for, never fewer.
	baseTree, _ := specgraph.Parse(base)
	for _, change := range specgraph.Changes(baseTree, headTree) {
		if !slices.Equal(change.What, []string{"removed"}) {
			c.Written = append(c.Written, change.ID)
		}
	}
	return c, nil
}

// snapshotFiles is the spec files of commit as SpecPushed stored them, each by its path in the
// repository. A commit with no snapshot, and a snapshot that names a blob spec_blobs does not hold,
// are errors.
func snapshotFiles(ctx context.Context, q graphstore.Queryer, repo, commit string) (map[string][]byte, error) {
	var names map[string]string // file name -> blob id
	err := q.QueryRow(ctx, `select files from spec_snapshots where repo = $1 and commit_sha = $2`, repo, commit).Scan(&names)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("specpush: Dispatch holds no snapshot of the spec files of %s at %s", repo, commit)
	}
	if err != nil {
		return nil, fmt.Errorf("specpush: read the snapshot of %s at %s: %w", repo, commit, err)
	}
	rows, err := q.Query(ctx, `select blob_sha, content from spec_blobs where repo = $1 and blob_sha = any($2)`, repo, slices.Collect(maps.Values(names)))
	if err != nil {
		return nil, fmt.Errorf("specpush: read the spec files of %s at %s: %w", repo, commit, err)
	}
	contents := map[string][]byte{}
	var sha string
	var content []byte
	if _, err := pgx.ForEachRow(rows, []any{&sha, &content}, func() error {
		contents[sha] = slices.Clone(content)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("specpush: read the spec files of %s at %s: %w", repo, commit, err)
	}
	files := make(map[string][]byte, len(names))
	for name, blob := range names {
		content, held := contents[blob]
		if !held {
			return nil, fmt.Errorf("specpush: the snapshot of %s at %s names the blob %s of %s, which Dispatch does not hold", repo, commit, blob, name)
		}
		files[Dir+"/"+name] = content
	}
	return files, nil
}

// notCurrent is each node of current, the current approved spec, that the files do not hold at its
// current text, statements first, then checks, components and interfaces, each in id order.
func notCurrent(current specgraph.Tree, compared specgraph.Comparison, approved specgraph.Approved) []NotCurrent {
	var nodes []NotCurrent
	add := func(kind, id string) {
		if held := compared.Holds[id]; !held.Present || !held.Current {
			versions := approved.Nodes[id].Versions
			nodes = append(nodes, NotCurrent{Kind: kind, ID: id, Held: held.Version, Current: versions[len(versions)-1].Version})
		}
	}
	for _, s := range current.Statements {
		add("statement", s.ID)
	}
	for _, c := range current.Checks {
		add("check", c.ID)
	}
	for _, c := range current.Components {
		kind := "component"
		if c.Interface {
			kind = "interface"
		}
		add(kind, c.ID)
	}
	return nodes
}
