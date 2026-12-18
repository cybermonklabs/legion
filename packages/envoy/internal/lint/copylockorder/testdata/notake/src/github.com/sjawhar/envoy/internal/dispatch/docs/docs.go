// Package docs takes its copy lock through a take the rule does not know.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

func Settle() error { return advisorystore.LockCopies("project").Exec() }
