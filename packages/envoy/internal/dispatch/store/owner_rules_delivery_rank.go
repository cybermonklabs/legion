package store

// OwnerReadsProjectRankOrder orders the issues of one project that the route has admitted by the rank of every issue
// that they block, one hidden from the caller too, as the project's events publish that order. It names no other
// project's issue.
const OwnerReadsProjectRankOrder OwnerRule = "read an admitted project's committed delivery-rank order"
