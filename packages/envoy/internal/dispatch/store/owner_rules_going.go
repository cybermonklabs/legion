package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerChecksGoingRunLimits reads how many runs of the acting person are queued, and whether the run that they continue
// has a follow-up. It counts their runs in projects that they no longer see, and gives nothing else of them. It also
// resolves what the asker sees, for a run that is about a project or an issue.
const OwnerChecksGoingRunLimits ownerrule.Rule = "check a person's own command-bar runs before queueing another"

// OwnerStatesGoingRun writes the node and the facts of a run that its person starts. Nobody is answered a row of the graph.
const OwnerStatesGoingRun ownerrule.Rule = "state a command-bar run in the graph"

// OwnerRecordsGoingRunGrant writes only the reference to the credential that an admitted command-bar run acts with.
const OwnerRecordsGoingRunGrant ownerrule.Rule = "record an admitted command-bar run's credential reference"

// OwnerReadsGoingRunGrant reads and locks only that reference and the agent token it names, to judge whether the run
// may still act. It gives access to no run content.
const OwnerReadsGoingRunGrant ownerrule.Rule = "validate an admitted command-bar run's credential reference"

// OwnerReadsOwnAnswer reads the question that the caller asked and the frames of its answer, from rows that one hidden item among
// the answer's sources hides from a request. The caller then gets the notice of a withdrawn answer in place of the frames.
const OwnerReadsOwnAnswer ownerrule.Rule = "read the caller's own question and the frames of its answer"

// OwnerEndsOwnAnswer stores the ending of an answer that its asker stops, and when they stopped it. It tells them only that
// time. One hidden item among the answer's sources hides the question and its frames from a request, and a stop has to end such
// an answer too.
const OwnerEndsOwnAnswer ownerrule.Rule = "end the caller's own answer when they stop it"
