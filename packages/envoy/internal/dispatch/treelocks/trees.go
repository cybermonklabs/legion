package treelocks

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

// Trees are the issue trees that a transaction holds, and the Holder of its later reads: it takes
// no more locks.
type Trees struct {
	Rounds int

	tx     pgx.Tx
	held   map[int32]advisorystore.Mode
	read   map[string]struct{}
	absent map[string]struct{}
}

// Count is how many trees the transaction holds.
func (t *Trees) Count() int { return len(t.held) }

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
	conflict := &ConflictError{Rounds: t.Rounds}
	for issue, at := range unheld {
		if _, created := t.absent[issue]; !created {
			return fmt.Errorf("dispatch: a dependency check reads %s, and its write does not hold the issue tree of %s", issue, at.root)
		}
		conflict.Trees = append(conflict.Trees, at.root)
	}
	if len(conflict.Trees) == 0 {
		return nil
	}
	slices.Sort(conflict.Trees)
	conflict.Trees = slices.Compact(conflict.Trees)
	return conflict
}

// Created tells the trees that the transaction itself made issue. No other transaction can name or
// change it before the commit, so a check reads it with no lock and it is no late issue.
func (t *Trees) Created(issue string) { t.read[issue] = struct{}{} }

// Covers says whether the transaction holds each tree that write names, in the mode that write needs.
// It runs no Walk.
func (t *Trees) Covers(ctx context.Context, write Write) (bool, error) {
	unheld, err := t.unheld(ctx, write.named(ctx))
	return len(unheld) == 0, err
}

func covers(held, wanted advisorystore.Mode) bool {
	return held == advisorystore.Exclusive || held == wanted
}

func (t *Trees) unheld(ctx context.Context, wanted needs) (map[string]treeRoot, error) {
	unread := make([]string, 0, len(wanted))
	for issue, need := range wanted {
		if _, read := t.read[issue]; !read || need.mode != advisorystore.Shared {
			unread = append(unread, issue)
		}
	}
	roots, err := readRoots(ctx, t.tx, unread)
	if err != nil {
		return nil, err
	}
	for _, issue := range unread {
		at, exists := roots[issue]
		if !exists {
			t.absent[issue] = struct{}{}
			continue
		}
		if _, created := t.absent[issue]; created {
			continue
		}
		need := wanted[issue]
		if covers(t.held[at.id], need.mode) && (!need.newRoot || covers(t.held[at.ownID], need.mode)) {
			t.read[issue] = struct{}{}
			delete(roots, issue)
		}
	}
	return roots, nil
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
	select named.key, hashtext(named.key), coalesce(top.at, ''), coalesce(hashtext(top.at), 0)
	from issues named
	left join up top on top.issue = named.key and top.above is null
	where named.key = any($1)`

func readRoots(ctx context.Context, tx pgx.Tx, issues []string) (map[string]treeRoot, error) {
	roots := make(map[string]treeRoot, len(issues))
	if len(issues) == 0 {
		return roots, nil
	}
	err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, readRootsSQL, issues)
		if err != nil {
			return err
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
		return err
	})
	return roots, err
}
