// Package bucket is the Bazel remote cache's bucket as the upload job writes it and the daily
// comparison reads it: the layout of its objects, the interface the upload writes through, the
// retries of R20 around each call, and Cloud Storage's implementation of that interface (gcs.go).
// bucketfake is the stand-in every test of the upload runs against.
//
// # The layout
//
// The bucket holds two namespaces (dispatch://INFRA-7803 spec, R3): the shared one, at the root,
// which every run but the drills' reads and writes, and the drills' own, under the prefix
// scratch/, which only dispatched runs of scratch/ branches read and write. Each holds, under its
// prefix:
//
//   - ac/<hash>: the action-cache entry of the action digest <hash>, an ActionResult
//     (actionresult.go), as bazel-remote's --storage_mode=uncompressed names it
//     (cache/httpproxy/httpproxy.go of bazel-remote; TestLayoutMatchesBazelRemoteFixture holds the
//     names to the objects a real bazel-remote wrote);
//   - cas/<hash>: the blob whose SHA-256 is <hash>;
//   - index/v1/<input key>/<hash>/<run>-<attempt>-<invocation>-<shard>.json: one index row of an
//     executed test spawn (dispatch://INFRA-7799's input key, its action digest, the status, the
//     target and shard, the run, the attempt, the job, the invocation and the head commit), which
//     the daily comparison lists by input key;
//   - uploads/<run>-<attempt>: the marker the upload of a run's attempt writes last.
//
// Each object the upload writes carries the metadata legion-kind (pass, failure, blob, row or
// marker), legion-run and legion-attempt, so the bucket's object listing is its write log. A pass
// entry, the index row of a pass and each blob carry a customTime, which the bucket's lifecycle
// rules (Lifecycle) count from; a failure entry, the index row of a failure and a marker carry
// none, so no rule deletes them.
//
// # The writes
//
// A failure is written over any object (Put); a pass and a blob only where no object is
// (Create, Cloud Storage's ifGenerationMatch=0), so a pass never replaces a failure, in either
// order of the two writes.
package bucket

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

// ErrNotExist is the answer for an object the bucket does not hold.
var ErrNotExist = errors.New("no such object")

// ErrExists is a conditional create's answer where the bucket holds an object of that name
// (Cloud Storage's 412).
var ErrExists = errors.New("the object exists")

// Kind is what an object is, the metadata legion-kind of each object the upload writes.
type Kind string

// The kinds of object the upload writes.
const (
	KindPass    Kind = "pass"
	KindFailure Kind = "failure"
	KindBlob    Kind = "blob"
	KindRow     Kind = "row"
	KindMarker  Kind = "marker"
)

// The metadata keys of each object the upload writes.
const (
	MetaKind    = "legion-kind"
	MetaRun     = "legion-run"
	MetaAttempt = "legion-attempt"
)

// Meta is what a write sets beside an object's bytes.
type Meta struct {
	Kind    Kind
	Run     int64
	Attempt int
	// CustomTime is the object's customTime; zero for none.
	CustomTime time.Time
}

// Metadata is the object's custom metadata.
func (m Meta) Metadata() map[string]string {
	return map[string]string{MetaKind: string(m.Kind), MetaRun: strconv.FormatInt(m.Run, 10), MetaAttempt: strconv.Itoa(m.Attempt)}
}

// Attrs is what the bucket says of one object.
type Attrs struct {
	Name       string
	Size       int64
	Generation int64
	// CustomTime is zero where the object has none.
	CustomTime time.Time
	Metadata   map[string]string
}

// Body opens the bytes of a write; a write calls it once for each try.
type Body func() (io.ReadCloser, error)

// Bytes is a Body of b.
func Bytes(b []byte) Body {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

// File is a Body of the file at path.
func File(path string) Body {
	return func() (io.ReadCloser, error) { return os.Open(path) }
}

// Bucket is the bucket's calls that the upload and the daily comparison make. Each is one try:
// WithRetry adds R20's tries.
type Bucket interface {
	// Attrs answers the object's attributes, or ErrNotExist.
	Attrs(ctx context.Context, name string) (Attrs, error)
	// Read answers the object's bytes, or ErrNotExist.
	Read(ctx context.Context, name string) ([]byte, error)
	// List answers the attributes of every object whose name starts with prefix, by name.
	List(ctx context.Context, prefix string) ([]Attrs, error)
	// Put writes the object over any object of its name.
	Put(ctx context.Context, name string, body Body, meta Meta) error
	// Create writes the object only where the bucket holds none of its name, and answers
	// ErrExists where it does.
	Create(ctx context.Context, name string, body Body, meta Meta) error
	// SetCustomTime sets the object's customTime to t, which must not be before the one it has.
	SetCustomTime(ctx context.Context, name string, t time.Time) error
}

// HTTPError is an answer of the bucket with a status other than the ones ErrNotExist and
// ErrExists stand for.
type HTTPError struct {
	Code int
	Err  error
}

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d: %v", e.Code, e.Err) }

func (e *HTTPError) Unwrap() error { return e.Err }

// Namespace is one of the bucket's two namespaces, by the prefix of its names.
type Namespace string

// The bucket's two namespaces.
const (
	// Shared is the namespace of every run but the drills'.
	Shared Namespace = ""
	// Scratch is the drills' namespace, which only dispatched runs of scratch/ branches write.
	Scratch Namespace = "scratch/"
)

// String names the namespace for a log.
func (n Namespace) String() string {
	if n == Shared {
		return "shared"
	}
	return string(n)
}

// AC is the name of the action-cache entry of the action digest hash.
func (n Namespace) AC(hash string) string { return string(n) + "ac/" + hash }

// CAS is the name of the blob whose SHA-256 is hash.
func (n Namespace) CAS(hash string) string { return string(n) + "cas/" + hash }

// IndexKey is the prefix of every index row of the input key.
func (n Namespace) IndexKey(inputKey string) string { return string(n) + "index/v1/" + inputKey + "/" }

// IndexRow is the name of the index row of one executed test spawn: its input key, its action
// digest, the GitHub run and attempt, the Bazel invocation id and Bazel's shard number.
func (n Namespace) IndexRow(inputKey, hash string, run int64, attempt int, invocation string, shard int32) string {
	return fmt.Sprintf("%s%s/%d-%d-%s-%d.json", n.IndexKey(inputKey), hash, run, attempt, invocation, shard)
}

// Marker is the name of the marker the upload of a run's attempt writes last.
func (n Namespace) Marker(run int64, attempt int) string {
	return fmt.Sprintf("%suploads/%d-%d", n, run, attempt)
}

// Rule is one of the bucket's lifecycle rules: delete each object under Prefix (within a
// namespace) whose customTime is DaysSinceCustomTime days old. An object with no customTime
// matches no rule.
type Rule struct {
	Prefix              string
	DaysSinceCustomTime int
}

// Lifecycle is the bucket's rules, as theorem-labs/agent-infra's bootstrap program declares them
// (dispatch://INFRA-7803 plan, "The bucket and its identities"): a blob outlives each entry that
// names it by a day, and an index row outlives its entry by 15 days.
var Lifecycle = []Rule{
	{Prefix: "cas/", DaysSinceCustomTime: 31},
	{Prefix: "ac/", DaysSinceCustomTime: 30},
	{Prefix: "index/", DaysSinceCustomTime: 45},
}
