package store

// OwnerRecordsGoingRunGrant writes only the reference to the credential that an admitted command-bar run acts with.
const OwnerRecordsGoingRunGrant OwnerRule = "record an admitted command-bar run's credential reference"

// OwnerReadsGoingRunGrant reads and locks only that reference and the agent token it names, to judge whether the run
// may still act. It gives access to no run content.
const OwnerReadsGoingRunGrant OwnerRule = "validate an admitted command-bar run's credential reference"
