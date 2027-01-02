package treelocks

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// Trees are the issue trees that a transaction holds, and the Holder of its later reads: it takes
// no more locks.
type Trees struct {
	tx     pgx.Tx
	rounds int
	held   map[int32]advisorystore.Mode
	read   map[string]struct{}
	absent map[string]struct{}
}

// NoTrees are the trees of a transaction that holds none.
func NoTrees(tx pgx.Tx) *Trees {
	return &Trees{tx: tx, held: map[int32]advisorystore.Mode{}, read: map[string]struct{}{}, absent: map[string]struct{}{}}
}

// Hold answers an error for an issue that the write may not go on with. One that the round looked for
// and did not find, and that exists now, is a ConflictError, also in a tree that the transaction
// holds: what the round finds decides which trees the write takes and in which mode. Any other issue
// whose tree the transaction does not hold is an error that names it, since the write's Walk then
// reads less than its checks do.
func (t *Trees) Hold(ctx context.Context, issues []string) error {
	unheld, err := t.unheld(ctx, shared(issues))
	if err != nil {
		return err
	}
	for issue, roots := range unheld {
		if _, created := t.absent[issue]; !created {
			return fmt.Errorf("dispatch: a dependency check reads %s, and its write does not hold the issue tree of %s", issue, strings.Join(roots, ", "))
		}
	}
	if len(unheld) == 0 {
		return nil
	}
	return &ConflictError{Rounds: t.rounds, Trees: rootsOf(unheld)}
}

// Created tells the trees that the transaction itself made issue. No other transaction can name or
// change it before the commit, so a check reads it with no lock and it is no late issue.
func (t *Trees) Created(issue string) { t.read[issue] = struct{}{} }

// Covers says whether the transaction holds the tree of each issue that named names, in the mode that
// it needs.
func (t *Trees) Covers(ctx context.Context, named Named) (bool, error) {
	missing, _, err := t.Missing(ctx, named)
	return len(missing) == 0, err
}

// Missing names, by its root, each tree that named needs and that the transaction does not hold in the
// mode that it needs. needed is how many trees named needs, held or not.
func (t *Trees) Missing(ctx context.Context, named Named) (missing []string, needed int, err error) {
	wanted := named.needs(ctx)
	roots, err := wanted.roots(ctx, t.tx)
	if err != nil {
		return nil, 0, err
	}
	return rootsOf(t.unheldIn(roots, t.unread(wanted), wanted)), len(locksOf(wanted, roots)), nil
}

func rootsOf(unheld map[string][]string) []string {
	roots := slices.Concat(slices.Collect(maps.Values(unheld))...)
	slices.Sort(roots)
	return slices.Compact(roots)
}

func covers(held, wanted advisorystore.Mode) bool {
	return held == advisorystore.Exclusive || held == wanted
}

func (t *Trees) unread(wanted needs) []string {
	unread := make([]string, 0, len(wanted))
	for issue, need := range wanted {
		if _, read := t.read[issue]; !read || need.mode != advisorystore.Shared {
			unread = append(unread, issue)
		}
	}
	return unread
}

func (t *Trees) unheld(ctx context.Context, wanted needs) (map[string][]string, error) {
	unread := t.unread(wanted)
	roots, err := readRoots(ctx, t.tx, unread)
	if err != nil {
		return nil, err
	}
	return t.unheldIn(roots, unread, wanted), nil
}

func (t *Trees) unheldIn(roots map[string]treeRoot, unread []string, wanted needs) map[string][]string {
	unheld := map[string][]string{}
	for _, issue := range unread {
		at, exists := roots[issue]
		if !exists {
			t.absent[issue] = struct{}{}
			continue
		}
		need := wanted[issue]
		_, created := t.absent[issue]
		if created || !covers(t.held[at.id], need.mode) {
			unheld[issue] = append(unheld[issue], at.root)
		}
		if need.newRoot && !covers(t.held[at.ownID], need.mode) {
			unheld[issue] = append(unheld[issue], issue)
		}
		if len(unheld[issue]) == 0 {
			t.read[issue] = struct{}{}
		}
	}
	return unheld
}

type treeRoot struct {
	root      string
	id, ownID int32
}

const readRootsSQL = `
	with recursive up (issue, at, above) as (
		select key, key, parent_key from issues where key = any($1)
		union
		select up.issue, parent.key, parent.parent_key from up join issues parent on parent.key = up.above
	)
	select named.key, pg_catalog.hashtext(named.key), coalesce(top.at, ''), coalesce(pg_catalog.hashtext(top.at), 0)
	from issues named
	left join up top on top.issue = named.key and top.above is null
	where named.key = any($1)`

func readRoots(ctx context.Context, tx pgx.Tx, issues []string) (map[string]treeRoot, error) {
	roots := make(map[string]treeRoot, len(issues))
	if len(issues) == 0 {
		return roots, nil
	}
	rows, err := tx.Query(ctx, readRootsSQL, issues)
	if err != nil {
		return nil, err
	}
	var issue string
	var at treeRoot
	_, err = pgx.ForEachRow(rows, []any{&issue, &at.ownID, &at.root, &at.id}, func() error {
		if at.root == "" {
			return fmt.Errorf("dispatch: %s is its own ancestor, so its issue tree has no root", issue)
		}
		roots[issue] = at
		return nil
	})
	return roots, err
}
