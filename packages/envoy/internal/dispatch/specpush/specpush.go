// Package specpush stores the spec files of each spec source at each push and compares them with
// the approved spec, so the reviewer of a change reads the answer for each push of it.
//
// A push of any branch of a repository that a project names as an enabled spec source
// (spec_sources) is handed to Comparer.SpecPushed by the delivery intake. It reads the spec files
// of the pushed commit through the GitHub App, and those of the commit the change is compared
// from: the merge base of the commit with the source's branch, or the commit itself for a push of
// that branch. It stores both snapshots (spec_snapshots, each file's content once in spec_blobs)
// and the push (spec_pushes). Read compares the stored files with the approved spec as it is at
// the read (specstore.Approved), so a later approval changes the answer and no stored answer goes
// stale.
package specpush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Dir is the directory of a repository that holds its spec files. Which of its entries are spec
// files is specgraph.IsFile's rule, the one rule spec-check reads a directory by.
const Dir = ".dispatch/spec"

// ErrNoComparison is a read of a commit that Dispatch holds no push of to the spec source. A read
// never answers the empty tree for it: a commit Dispatch did not read has not been compared.
var ErrNoComparison = errors.New("specpush: Dispatch holds no push of the commit to the spec source")

// Comparer stores the spec files of a spec source at each push of it.
type Comparer struct {
	database *store.Store
	github   *githubapp.Client
}

// NewComparer is the comparer that reads GitHub through github and writes database. A nil github,
// a server with no App key, makes SpecPushed read and store nothing.
func NewComparer(database *store.Store, github *githubapp.Client) *Comparer {
	return &Comparer{database: database, github: github}
}

// source is one enabled spec source of a repository: its project and branch.
type source struct {
	project, branch string
}

// SpecPushed stores the spec files of a push of branch to repo at after, for each project that
// names repo an enabled spec source: the snapshot of after, the snapshot of the commit it is
// compared from, and the push. repo is the push's `owner/name` in GitHub's case, matched with the
// lower-cased name a spec source stores; branch is the ref without `refs/heads/`. A push that
// deletes the branch (after is no commit SHA) and a push of a repository that no project names
// read nothing. The commit a push of the source's branch is compared from is the commit itself;
// for any other branch it is the merge base of after with the source's branch. Each source is
// stored on its own, and the error joins the failures of those it could not store.
//
// It reads the pool, so ctx must hold no connection of it.
func (c *Comparer) SpecPushed(ctx context.Context, repo, branch, after string) error {
	if c == nil || c.github == nil || !isCommit(after) {
		return nil
	}
	repo = strings.ToLower(repo)
	sources, err := c.sources(ctx, repo)
	if err != nil || len(sources) == 0 {
		return err
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	token, err := c.github.RepositoryToken(ctx, owner, name)
	if err != nil {
		return fmt.Errorf("specpush: the token of %s: %w", repo, err)
	}
	read := snapshotRead{comparer: c, token: token, owner: owner, name: name, repo: repo}
	if err := read.snapshot(ctx, after); err != nil {
		return err
	}
	var failed []error
	for _, s := range sources {
		if err := read.push(ctx, s, branch, after); err != nil {
			failed = append(failed, fmt.Errorf("specpush: the push of %s to %s for %s: %w", branch, repo, s.project, err))
		}
	}
	return errors.Join(failed...)
}

// sources is every enabled spec source of repo, by project.
func (c *Comparer) sources(ctx context.Context, repo string) ([]source, error) {
	rows, err := c.database.Pool.Query(ctx, `select project_key, branch from spec_sources where repo = $1 and enabled order by project_key`, repo)
	if err != nil {
		return nil, fmt.Errorf("specpush: read the spec sources of %s: %w", repo, err)
	}
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var s source
		return s, row.Scan(&s.project, &s.branch)
	})
	if err != nil {
		return nil, fmt.Errorf("specpush: read the spec sources of %s: %w", repo, err)
	}
	return sources, nil
}

// snapshotRead is the reads of one push of one repository, under one installation token.
type snapshotRead struct {
	comparer                 *Comparer
	token, owner, name, repo string
}

// push stores the push of branch at after for s: the snapshot of the commit after is compared
// from, then the push itself, unless an earlier push of after holds its row.
func (r snapshotRead) push(ctx context.Context, s source, branch, after string) error {
	base := after
	if branch != s.branch {
		var err error
		if base, err = r.comparer.github.MergeBase(ctx, r.token, r.owner, r.name, s.branch, after); err != nil {
			return err
		}
		if err := r.snapshot(ctx, base); err != nil {
			return err
		}
	}
	_, err := r.comparer.database.Pool.Exec(ctx, `
		insert into spec_pushes (project_key, repo, commit_sha, branch, source_branch, base_sha)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (project_key, repo, commit_sha) do nothing`,
		s.project, r.repo, after, branch, s.branch, base)
	return err
}

// snapshot stores the spec files of commit, unless Dispatch holds them: the directory's listing
// of the entries specgraph.IsFile keeps (githubapp.Client.Dir), and each blob of it that
// spec_blobs does not hold yet (githubapp.Client.DirFiles), in one transaction. A commit that
// holds no spec directory is a snapshot of no file.
func (r snapshotRead) snapshot(ctx context.Context, commit string) error {
	pool := r.comparer.database.Pool
	var held bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from spec_snapshots where repo = $1 and commit_sha = $2)`, r.repo, commit).Scan(&held); err != nil {
		return fmt.Errorf("specpush: read the snapshot of %s at %s: %w", r.repo, commit, err)
	}
	if held {
		return nil
	}
	listing, err := r.comparer.github.Dir(ctx, r.token, r.owner, r.name, commit, Dir, specgraph.IsFile)
	if err != nil {
		return fmt.Errorf("specpush: list %s of %s at %s: %w", Dir, r.repo, commit, err)
	}
	files := make(map[string]string, len(listing.Files))
	blobs := make([]string, 0, len(listing.Files))
	for _, file := range listing.Files {
		files[file.Name] = file.SHA
		blobs = append(blobs, file.SHA)
	}
	var missing []string
	if err := pool.QueryRow(ctx, `
		select coalesce(array_agg(distinct b.sha), '{}') from unnest($2::text[]) b(sha)
		where not exists (select 1 from spec_blobs s where s.repo = $1 and s.blob_sha = b.sha)`, r.repo, blobs).Scan(&missing); err != nil {
		return fmt.Errorf("specpush: read the blobs of %s: %w", r.repo, err)
	}
	unread := githubapp.Dir{SHA: listing.SHA}
	for _, file := range listing.Files {
		if i := slices.Index(missing, file.SHA); i >= 0 {
			unread.Files = append(unread.Files, file)
			missing[i] = "" // each blob is read once, whatever names it holds
		}
	}
	contents, err := r.comparer.github.DirFiles(ctx, r.token, r.owner, r.name, unread)
	if err != nil {
		return fmt.Errorf("specpush: read %s of %s at %s: %w", Dir, r.repo, commit, err)
	}
	named, err := json.Marshal(files)
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, file := range unread.Files {
		if _, err := tx.Exec(ctx, `insert into spec_blobs (repo, blob_sha, content) values ($1, $2, $3) on conflict do nothing`,
			r.repo, file.SHA, contents[file.Name]); err != nil {
			return fmt.Errorf("specpush: store a blob of %s: %w", r.repo, err)
		}
	}
	if _, err := tx.Exec(ctx, `insert into spec_snapshots (repo, commit_sha, tree_sha, files) values ($1, $2, $3, $4) on conflict do nothing`,
		r.repo, commit, listing.SHA, named); err != nil {
		return fmt.Errorf("specpush: store the snapshot of %s at %s: %w", r.repo, commit, err)
	}
	return tx.Commit(ctx)
}

// isCommit is whether sha is one full commit SHA other than the zero SHA GitHub names a deleted
// branch's head by.
func isCommit(sha string) bool {
	if len(sha) != 40 || strings.Trim(sha, "0") == "" {
		return false
	}
	return strings.Trim(sha, "0123456789abcdef") == ""
}
