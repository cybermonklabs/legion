package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsIssueActors reads who acted on an issue whose row the request's own role has just read: of its events the actor, the
// type and the newest time, the role holders that an event names, and the title of each agent that the server found the caller
// sees. The policies hide an event whose message quotes a project that the reader does not see, so its author would look like
// somebody who never worked on the issue, and from a limited member the title of an agent whose credential names no project.
// Nothing of the message is answered.
const OwnerReadsIssueActors ownerrule.Rule = "read who acted on an issue that the caller reads"

// OwnerReadsProjectRuns reads the finished issues of a project whose row the request's own role has just read, with their plans
// and runs. Some of these tables belong to the server alone, so no request reads them. What a plan names of other projects is
// judged after it, by what the caller sees.
const OwnerReadsProjectRuns ownerrule.Rule = "read the plans and runs of a project that the caller reads"
