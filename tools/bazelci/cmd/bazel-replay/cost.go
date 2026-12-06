package main

import "github.com/sjawhar/legion/tools/bazelci/gibtime"

// The cache's own cost (dispatch://INFRA-7803 spec R10): the bucket's storage, its operations and
// the bytes the runners download from it, priced at Google Cloud Storage's list prices for a
// single-region bucket of Standard storage in the bucket's region, us-west1, read on 2026-12-06
// from https://cloud.google.com/storage/pricing (flat namespace).
const (
	// storagePerGiBHour is Standard storage in the Oregon (us-west1) column of the page's
	// regional table: "$0.000027397 / 1 gibibyte hour" ($0.02 a GiB-month), read 2026-12-06.
	storagePerGiBHour = 0.000027397
	// classAPerThousand and classBPerThousand are the operations of Standard storage in a single
	// region, flat namespace, per 1,000: class A holds the inserts and patches, class B the gets.
	classAPerThousand = 0.005
	classBPerThousand = 0.0004
	// egressPerGiB is "Data transfer to Worldwide Destinations (excluding Asia & Australia)", from
	// 0 to 10 TiB a month: GitHub-hosted runners reach the bucket over the internet (the spec's
	// Research, "Bytes and requests are measured per job", from the remote-cache survey's section 10).
	egressPerGiB = 0.12
)

// The same page: "Generally, you are not charged for operations that return 307, 4xx, or 5xx
// responses." So a lookup that misses (404) and a conditional create refused (412) cost nothing.

// lifecycle is the bucket's rules (dispatch://INFRA-7803 plan, "The bucket and its identities"):
// ac/ objects 30 days, cas/ objects 31 days and index/ objects 45 days after their customTime.
// The replay's bucket starts empty and keeps each object it writes, so no rule deletes one inside
// a 7-day window; the rules go to gibtime as the cost reading's do.
var lifecycle = []gibtime.Rule{{Prefix: "ac/", DaysSinceCustomTime: 30}, {Prefix: "cas/", DaysSinceCustomTime: 31}, {Prefix: "index/", DaysSinceCustomTime: 45}}

// actionResultBytes is the size of one ActionResult entry, ac/<D>: the median of the six entries
// of the captured disk cache, tools/bazelci/testdata/bazel/cold/disk-cache/ac (304, 319, 328, 333,
// 341 and 615 bytes; `find tools/bazelci/testdata/bazel/cold/disk-cache/ac -type f -printf '%s\n'`).
// Neither the compact log (whose spawn digest sizes the Action, not its result) nor the build
// events give an ActionResult's size, so every entry takes this one.
const actionResultBytes = 330

// Size is one test shard's outputs as its artifact's manifest records them: the blobs of the
// files its result names, their bytes, and each file by exec path.
type Size struct {
	Blobs int
	Bytes int64
	Files []File
}

// File is one output file and its bytes.
type File struct {
	Path  string
	Bytes int64
}

// Sizes holds each test target's Size by shard (index 0 is shard 1).
type Sizes map[string][]Size

// CacheCost is what the runs of one write path cost the bucket over the window.
type CacheCost struct {
	// Reads are the requests of the jobs' bazel-remote to the bucket: a lookup of each entry
	// (ac/<D>), a blob of each served test's outputs, and each blob a spawn that runs on the
	// runner reads from a served spawn; Misses are the lookups answered 404.
	Reads, Misses int64
	// Downloaded is the bytes the jobs read from the bucket.
	Downloaded int64
	// Writes are the upload job's charged writes (class A): each blob and ActionResult it creates
	// and each test's index row; Refused are its conditional creates answered 412.
	Writes, Refused int64
	// StoredBytes and StoredObjects are what the bucket gains, each object counted once.
	StoredBytes, StoredObjects int64
}

// JobCost is what one job, over every run, read from the bucket.
type JobCost struct {
	Reads, Misses, Downloaded int64
}

// CostPerChange is a write path's cost per merged change: storage in GiB-hours at the low and the
// high end (gibtime), class A and class B operations, downloaded GiB, and their price in dollars
// at the list prices above, at each end.
type CostPerChange struct {
	StorageLowGiBHours, StorageHighGiBHours float64
	ClassA, ClassB, DownloadGiB             float64
	DollarsLow, DollarsHigh                 float64
}

// CostPerMerged divides p's cost by the merged changes and prices it.
func (r *Result) CostPerMerged(p writePath) CostPerChange {
	if r.Merged == 0 {
		return CostPerChange{}
	}
	c, s, n, gib := r.Paths[p].Cost, r.Paths[p].Storage, float64(r.Merged), float64(1<<30)
	per := CostPerChange{
		StorageLowGiBHours:  s.LowGiBHours / n,
		StorageHighGiBHours: s.HighGiBHours / n,
		ClassA:              float64(c.Writes) / n,
		ClassB:              float64(c.Reads-c.Misses) / n,
		DownloadGiB:         float64(c.Downloaded) / gib / n,
	}
	rest := per.ClassA*classAPerThousand/1000 + per.ClassB*classBPerThousand/1000 + per.DownloadGiB*egressPerGiB
	per.DollarsLow = per.StorageLowGiBHours*storagePerGiBHour + rest
	per.DollarsHigh = per.StorageHighGiBHours*storagePerGiBHour + rest
	return per
}
