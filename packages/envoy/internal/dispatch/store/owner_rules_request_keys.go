package store

// OwnerMaintainsRequestKeys keeps deduplication identity and committed recovery state findable
// after the caller loses access. Cached answers still require current source authorization.
const OwnerMaintainsRequestKeys OwnerRule = "maintain a keyed request's execution identity and recovery"
