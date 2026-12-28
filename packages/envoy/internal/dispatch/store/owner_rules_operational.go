package store

// OwnerReadsNewIssueSettings reads only the deployment's singleton label and session so hidden
// settings do not silently restore environment defaults. It grants no issue-creation authority.
const OwnerReadsNewIssueSettings OwnerRule = "read the deployment's new-issue defaults"

// OwnerWritesNewIssueSettings replaces or deletes only the singleton defaults after the route's
// deployment, settings-scope and actor checks, without elevating any issue write.
const OwnerWritesNewIssueSettings OwnerRule = "write the authorized deployment's new-issue defaults"

// OwnerReadsCIReconcilePasses reads only operational pass history and its process-liveness state
// after the route's sight gate. It grants no repository, results or CI-evidence access.
const OwnerReadsCIReconcilePasses OwnerRule = "read the admitted CI reconcile pass history"
