package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerChecksGoingRunLimits reads how many runs of the acting person are queued, and whether the run that they continue
// has a follow-up. It counts their runs in projects that they no longer see, and gives nothing else of them. It also
// resolves what the asker sees, for a run that is about a project or an issue, and reads the approval mode that the
// person saved for new conversations.
const OwnerChecksGoingRunLimits ownerrule.Rule = "check a person's own command-bar runs before queueing another"

// OwnerRecordsGoingRunGrant writes only the reference to the credential that an admitted command-bar run acts with.
const OwnerRecordsGoingRunGrant ownerrule.Rule = "record an admitted command-bar run's credential reference"

// OwnerReadsGoingRunGrant reads and locks only that reference and the agent token it names, to judge whether the run
// may still act. It gives access to no run content.
const OwnerReadsGoingRunGrant ownerrule.Rule = "validate an admitted command-bar run's credential reference"
