//go:build testhooks

package store

import "strings"

// PullRequestHeadLockKeyOf is PullRequestHeadLockKey for the repository that the SQL expression repo names, as it is
// spelled, in lower case. Every running build and the lock registry (store/advisorystore) take this key, so a trailing
// .git stays in it.
func PullRequestHeadLockKeyOf(repo string) string {
	return strings.Replace(PullRequestHeadLockKey, "$1", repo, 1)
}
