package store

// OwnerRevalidatesGoingRunGrant reads only the original credential backing an admitted
// command-bar run. Callers first validate an owned run and its review plan or a worker's
// live lease; run-owner and content checks remain outside this backing-read operation.
const OwnerRevalidatesGoingRunGrant OwnerRule = "revalidate an owned command-bar run's original credential"
