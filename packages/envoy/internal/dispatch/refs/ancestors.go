package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Ancestors are the issues above one issue, nearest first, those among them that its reader does not see too. So each
// method says what its keys are for, and only Seen's may reach an answer.
type Ancestors struct{ keys []string }

// AncestorsFrom are the issues above an issue whose parent is parent: parent itself, and then the issues above it.
func AncestorsFrom(parent string, above Ancestors) Ancestors {
	return Ancestors{keys: append([]string{parent}, above.keys...)}
}

// Seen are the ancestors that seen lets through, for an answer or an error.
func (a Ancestors) Seen(seen func(key string) bool) []string {
	return slices.DeleteFunc(slices.Clone(a.keys), func(key string) bool { return !seen(key) })
}

// ForLocks are all ancestors, for the rows and trees that a write locks.
func (a Ancestors) ForLocks() []string { return slices.Clone(a.keys) }

// ForEvent are all ancestors, for the event that the server stores. Each of its readers gets those that they see.
func (a Ancestors) ForEvent() []string { return append([]string{}, a.keys...) }

// ForStatusRule are all ancestors, for the rule on a parent's status, which a hidden parent breaks and reopens too.
func (a Ancestors) ForStatusRule() []string { return slices.Clone(a.keys) }

// ForMembership are all ancestors, for the argument of a statement that asks whether an item belongs to one of them. What
// such a statement answers about the item is for the caller to judge by what its reader sees.
func (a Ancestors) ForMembership() []string { return append([]string{}, a.keys...) }

// PathTo says whether key is one of the ancestors, and names the issues on the way up to it, key among them, that seen
// lets through.
func (a Ancestors) PathTo(key string, seen func(key string) bool) (path []string, found bool) {
	end := slices.Index(a.keys, key)
	if end < 0 {
		return nil, false
	}
	return Ancestors{keys: a.keys[:end+1]}.Seen(seen), true
}

// NearestOf is the nearest ancestor among keys that the caller names itself, and empty where none of them is one.
func (a Ancestors) NearestOf(keys []string) string {
	for _, key := range a.keys {
		if slices.Contains(keys, key) {
			return key
		}
	}
	return ""
}

// IssueAncestors reads the issues above the issue with the key, as the tables' owner: a check, a lock or an event that
// left out the ones that the caller does not see would judge, lock or record another tree.
func IssueAncestors(ctx context.Context, q store.Queryer, key string) (Ancestors, error) {
	if key == "" {
		return Ancestors{}, nil
	}
	return readAsOwner(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) (above Ancestors, err error) {
		if err = q.QueryRow(ctx, issueAncestorsStatement, key).Scan(&above.keys); err != nil {
			err = fmt.Errorf("read the ancestors of %s: %w", key, err)
		}
		return above, err
	})
}
