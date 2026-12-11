// Package legiontasks names the Legion task bucket. natsgrant.Listener keeps the bucket's reads for
// a listener of an earlier build, which read the bucket; no program of this build reads or writes
// it.
package legiontasks

// Bucket is the Legion task bucket's name.
const Bucket = "legion_tasks"
