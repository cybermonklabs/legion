package store

// OwnerReadsNewIssueSettings reads only the deployment's singleton label and session so hidden
// settings do not silently restore environment defaults. It grants no issue-creation authority.
const OwnerReadsNewIssueSettings OwnerRule = "read the deployment's new-issue defaults"

// OwnerWritesNewIssueSettings replaces or deletes only the singleton defaults after the route's
// deployment, settings-scope and actor checks, without elevating any issue write.
const OwnerWritesNewIssueSettings OwnerRule = "write the authorized deployment's new-issue defaults"

// OwnerReadsDeliverySettings reads only the deployment's singleton delivery configuration and
// reconcile status, without granting access to workflows or repository content.
const OwnerReadsDeliverySettings OwnerRule = "read the deployment's delivery settings"

// OwnerReplacesDeliverySettings keeps the authorized singleton replacement and reconcile-progress
// reset atomic after the route's deployment, settings-scope, actor and workflow validation.
const OwnerReplacesDeliverySettings OwnerRule = "replace delivery settings and reset reconcile progress"

// OwnerReadsCIReconcilePasses reads only operational pass history and its process-liveness state
// after the route's sight gate. It grants no repository, results or CI-evidence access.
const OwnerReadsCIReconcilePasses OwnerRule = "read the admitted CI reconcile pass history"
