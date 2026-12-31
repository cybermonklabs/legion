package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsCIReconcilePasses reads the history of the CI reconcile passes and which server processes are live, rows
// that belong to no project. It reads no repository, no check result and no CI record.
const OwnerReadsCIReconcilePasses ownerrule.Rule = "read the history of the CI reconcile passes"
