package store

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsNewIssueSettings reads only the deployment's stored label and session for new issues, so that settings that
// row security withholds do not silently give way to the environment's. The route withholds a session its caller may
// not see.
const OwnerReadsNewIssueSettings ownerrule.Rule = "read the deployment's new-issue defaults"

// OwnerWritesNewIssueSettings replaces or deletes only the deployment's label and session for new issues, after the
// route's scope and actor checks. A replacement keeps a session that its caller may not see, and the caller is not told.
const OwnerWritesNewIssueSettings ownerrule.Rule = "write the deployment's new-issue defaults"
