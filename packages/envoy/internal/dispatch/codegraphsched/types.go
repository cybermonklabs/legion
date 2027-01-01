// Package codegraphsched keeps the scheduler's decisions in Dispatch's Postgres store.
package codegraphsched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/buildersettings"
)

const (
	TickInterval   = 30 * time.Second
	RepairInterval = 5 * time.Minute
	uncreatedLimit = 23 * time.Hour
	retireAfter    = 7 * 24 * time.Hour
	gcInterval     = 24 * time.Hour
)

var (
	ErrInvalid    = errors.New("invalid CodeGraph scheduler input")
	ErrNotFound   = errors.New("CodeGraph scheduler record not found")
	ErrConflict   = errors.New("CodeGraph scheduler operation conflicts with the current state")
	ErrJobRefused = errors.New("CodeGraph scheduler job permanently refused")
	ErrJobMissing = errors.New("CodeGraph scheduler Job absent from the manager")
	// ErrSourceUnreadable means the scheduler holds no credential that reads the source's
	// repository: no read profile covers its owner, or the GitHub App is not installed on it or is
	// suspended there. The scheduler never reads a source with no credential.
	ErrSourceUnreadable = errors.New("source-unreadable")
)

type queries interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type DB interface {
	queries
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type Source struct {
	Repo              string `json:"repo"`
	RepositoryID      int64  `json:"repositoryId"`
	DefaultBranch     string `json:"defaultBranch"`
	Test              bool   `json:"test"`
	Enabled           bool   `json:"enabled"`
	AuthorizationOnly bool   `json:"authorizationOnly,omitempty"`
}

type SourceList struct {
	Revision int64    `json:"revision"`
	Sources  []Source `json:"sources"`
}

type EngineState string

const (
	Preparing EngineState = "preparing"
	Active    EngineState = "active"
	Retired   EngineState = "retired"
	Broken    EngineState = "broken"
)

type Engine struct {
	Hash          string            `json:"hash"`
	Release       string            `json:"release"`
	ArchiveSHA256 string            `json:"archiveSHA256"`
	JSON          json.RawMessage   `json:"engine"`
	Settings      map[string]string `json:"settings"`
	Test          bool              `json:"test"`
	State         EngineState       `json:"state"`
	Version       int64             `json:"version"`
	ActivatedAt   *time.Time        `json:"activatedAt,omitempty"`
	RetireAt      *time.Time        `json:"retireAt,omitempty"`
}

type Fault struct {
	Kind         string     `json:"kind,omitempty"`
	Bucket       string     `json:"bucket,omitempty"`
	Seconds      int        `json:"seconds,omitempty"`
	EveryAttempt bool       `json:"everyAttempt,omitempty"`
	Until        *time.Time `json:"until,omitempty"`
}

// String encodes the fault the test builder reads from its environment.
func (f Fault) String() string {
	switch f.Kind {
	case "hold-publish-until":
		if f.Until != nil {
			return f.Kind + ":" + f.Until.UTC().Format(time.RFC3339Nano)
		}
		return ""
	case "hold-publish":
		return strings.Join([]string{f.Kind, f.Bucket, strconv.Itoa(f.Seconds)}, ":")
	case "fail-upload":
		return f.Kind + ":" + f.Bucket
	default:
		return f.Kind
	}
}

type Chain struct {
	ID                             string
	Source                         Source
	Engine                         Engine
	InitializerReadback            *JobRequest  `json:"-"`
	InitializerReceiptReadback     bool         `json:"-"`
	AdditionalInitializerReadbacks []JobRequest `json:"-"`
}

type ChainFailure struct {
	Chain  Chain
	Reason string
}

type Entry struct {
	Generation  string
	Commit      string
	RunSequence int64
}

// IndexObservation carries the history read at one physical bucket for sequence verification.
type IndexObservation struct {
	Bucket               string
	Entries              []codegraphbases.Entry
	Retired              []codegraphbases.RetiredEntry
	ConflictingSequences bool
	ReadSeedReceipts     func(context.Context) (map[string]string, error)
}

// BucketState distinguishes an answer from an unreachable bucket. Empty requires a
// completed generation-object listing, and HighestRunSequence includes unusable entries.
// RunSequences includes the authoritative sequence of each listed and retired generation.
type BucketState struct {
	Readable           bool
	IndexMissing       bool
	Newest             *Entry
	Withdrawn          []string
	RunSequences       map[string]int64
	Empty              bool
	HighestRunSequence int64
	Index              *IndexObservation
	ObservedIndexes    []*IndexObservation
}

// SeedReceipts holds receipt names and generations from West and Central in that order.
// An empty map certifies a complete listing. A nil map supplies no evidence.
type SeedReceipts [2]map[string]string

type JobKind = buildersettings.JobKind

const (
	KindUpdate          = buildersettings.KindUpdate
	KindFull            = buildersettings.KindFull
	KindInitializeIndex = buildersettings.KindInitializeIndex
	KindList            = buildersettings.KindList
	KindWithdraw        = buildersettings.KindWithdraw
	KindBucketGC        = buildersettings.KindBucketGC
	KindRetire          = buildersettings.KindRetire
	KindFetchProbe      = buildersettings.KindFetchProbe
)

// JobNormalizationVersion identifies the comparison applied to newly sealed Job specs.
const JobNormalizationVersion = 1

type JobRequest struct {
	Kind                    JobKind
	Name                    string
	ChainID                 string
	RunID                   string
	Attempt                 int
	RetirementRunID         string `json:",omitempty"`
	RunSequence             int64
	Test                    bool
	Source                  Source `json:",omitzero"`
	Engine                  Engine `json:",omitzero"`
	Target                  string
	Predecessor             string
	Generation              string
	Worker                  string
	ComputeClass            string
	ExpectedCluster         string
	List                    SourceList
	Fault                   Fault
	Bundle                  *SourceBundle    `json:",omitempty"`
	BundleEvidence          *BundleEvidence  `json:",omitempty"`
	JobManifest             json.RawMessage  `json:",omitempty"`
	JobNormalizationVersion int              `json:",omitempty"`
	JobUID                  string           `json:",omitempty"`
	JobMismatch             *JobSpecMismatch `json:",omitempty"`
}

type ProbeStatus struct {
	Job     string  `json:"job"`
	State   string  `json:"state" enum:"open,done,failed,superseded,fallback,broken"`
	Outcome string  `json:"outcome,omitempty"`
	Result  *Result `json:"result,omitempty"`
}

type Job struct {
	UID      string
	Finished bool
}

// MismatchRecheck reports either the restored Job or an accepted, guarded deletion.
// A missing or unverified Job is reported as an error.
type MismatchRecheck struct {
	Restored *Job
	Deleted  bool
}

// ErrBuildJobReplaced accompanies a JobSpecMismatch when the manager returns a different UID for a build attempt's Job.
var ErrBuildJobReplaced = errors.New("manager returned a replacement Job for a recorded build Job")

// JobSpecMismatch records the observed Job UID and both normalized spec digests for an attempt.
// A replacement build Job can have the same digest as the recorded Job.
type JobSpecMismatch struct {
	UID, ExpectedHash, ObservedHash, ObservedAnnotation string
	LeaseGeneration                                     int64 `json:",omitempty"`
}

func (m *JobSpecMismatch) Error() string {
	return fmt.Sprintf("%s: expected %s, observed %s (annotation %q)", jobSpecMismatchOutcome, m.ExpectedHash, m.ObservedHash, m.ObservedAnnotation)
}

type BucketResult struct {
	Result        string            `json:"result"`
	Entry         string            `json:"entry,omitempty"`
	Receipt       string            `json:"receipt,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	ObservedIndex *IndexObservation `json:"-"`
	// InitializerReportedOK records a receipt whose index has not passed fresh readback.
	InitializerReportedOK bool `json:"-"`
}

type Result struct {
	Outcome                  string                  `json:"outcome,omitempty"`
	Buckets                  map[string]BucketResult `json:"buckets"`
	Pods                     []string                `json:"pods,omitempty"`
	Receipts                 map[string]int64        `json:"receipts,omitempty"`
	Parent                   string                  `json:"parent,omitempty"`
	ParentBucket             string                  `json:"parentBucket,omitempty"`
	Cluster                  string                  `json:"cluster,omitempty"`
	KubernetesServiceAccount string                  `json:"kubernetesServiceAccount,omitempty"`
	GoogleAccount            string                  `json:"googleAccount,omitempty"`
	Reason                   string                  `json:"reason,omitempty"`
	// Target is the commit the build Job built: on the direct route, the commit its own fetch of
	// the default branch found and recorded before it built.
	Target string `json:"target,omitempty"`
}

// SourceTarget is the source record a direct-route build Job writes before it builds: the commit
// its fetch of the default branch found, for the run it names.
type SourceTarget struct {
	Commit        string
	DefaultBranch string
	RepositoryID  int64
	Run           string
}

// Ports keeps repository, object store and Kubernetes access outside the scheduler's transactions.
// RenderJob returns the manifest to persist before submission.
// CreateJob checks ownership at submission and verifies the existing spec on AlreadyExists.
// AdoptJob checks the current Job's spec and returns the status of that same object.
// Both return ErrJobRefused for a terminal refusal or JobSpecMismatch for a same-owner spec mismatch.
// DeleteMismatchedJob rechecks the persisted mismatch against the exact UID before deletion.
// RunResult returns nil, nil only after proving absence in both buckets.
// A maintenance result with a scan error carries verified regional evidence without settling the attempt.
type Ports interface {
	Head(context.Context, Source) (string, error)
	ReadState(context.Context, Chain) ([2]BucketState, error)
	ReadSeedReceipts(context.Context, Chain) (SeedReceipts, error)
	ListJobs(context.Context) (map[string]struct{}, error)
	PrepareProbe(context.Context, JobRequest) (JobRequest, error)
	RenderJob(JobRequest) (json.RawMessage, error)
	CreateJob(context.Context, JobRequest, func() error) (Job, error)
	AdoptJob(context.Context, JobRequest, func() error) (Job, error)
	DeleteMismatchedJob(context.Context, JobRequest, func() error) (MismatchRecheck, error)
	RunResult(context.Context, JobRequest) (*Result, error)
	ObserveLag(context.Context, Chain, string, [2]BucketState) error
	ObserveFailure(Chain, string)
	ObserveFailures([]ChainFailure)
	// ReadSourceTarget reads the source record of the request's run. found is false only when no
	// record exists; a read error or conflicting records is an error.
	ReadSourceTarget(context.Context, JobRequest) (SourceTarget, bool, error)
}
