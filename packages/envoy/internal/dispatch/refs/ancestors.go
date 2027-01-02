package refs

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Ancestors are the issues above one issue, nearest first, those among them that its reader does not see too. Seen and
// PathTo leave those out for an answer. Whoever takes Every leaves them out before a key reaches an answer.
type Ancestors struct{ keys []string }

// AncestorsFrom are the issues above an issue whose parent is parent: parent itself, and then the issues above it.
func AncestorsFrom(parent string, above Ancestors) Ancestors {
	return Ancestors{keys: append([]string{parent}, above.keys...)}
}

// Seen are the ancestors that seen lets through, for an answer or an error.
func (a Ancestors) Seen(seen func(key string) bool) []string {
	return slices.DeleteFunc(slices.Clone(a.keys), func(key string) bool { return !seen(key) })
}

// Every is all ancestors, for what the server does with the whole tree: the locks of a write, its rules, its stored event and
// the argument of a statement. Who reads an event, or what such a statement answers, gets what they see of them and no more.
func (a Ancestors) Every() []string { return append([]string{}, a.keys...) }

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
