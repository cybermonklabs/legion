package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ErrBuildNoAnswer is a create whose outcome is unknown: the call sent the Job and got no answer
// that says whether the manager made it.
var ErrBuildNoAnswer = errors.New("build service: the create got no answer")

// BuildManagerCallLimit bounds one call to the API server of the build manager or of a worker,
// such as the create of a Job.
const BuildManagerCallLimit = 60 * time.Second

var errBuildTesterMissing = errors.New("dispatch: merge bot: the build-service tester is chosen and the bot has no build-service tester; no staging starts on GitHub in its place")

// BuildJob is a Job on the manager or on a worker and its terminal conditions.
type BuildJob struct {
	Name, UID        string
	Labels           map[string]string
	CreatedAt        time.Time
	CompletedAt      time.Time
	DeletionAt       time.Time
	Complete, Failed bool
	FailedReason     string
}

func (j BuildJob) holdsSlot() bool {
	return !j.Complete && !j.Failed && j.DeletionAt.IsZero()
}

// BuildWorkload is the Kueue Workload of a manager Job.
type BuildWorkload struct {
	Admitted   bool
	AdmittedAt time.Time
	Cluster    string
}

// BuildContainerEnd is one container's terminated state.
type BuildContainerEnd struct {
	Name     string `json:"name"`
	ExitCode int    `json:"exit_code"`
	Message  string `json:"message"`
}

// BuildPod is a worker Job's pod as Dispatch observed it. The journal keeps each NUL of a
// termination message as U+FFFD, and the watch holds the pod's message as written, so the tester
// compares a pod's end with its journaled copy after the same replacement.
type BuildPod struct {
	Name     string              `json:"name"`
	UID      string              `json:"uid"`
	OwnerUID string              `json:"owner_uid"`
	Phase    string              `json:"phase"`
	Ended    []BuildContainerEnd `json:"ended"`
}

func (p BuildPod) end(container string) (BuildContainerEnd, bool) {
	for _, end := range p.Ended {
		if end.Name == container {
			return end, true
		}
	}
	return BuildContainerEnd{}, false
}

func (p BuildPod) terminal() bool {
	_, testEnded := p.end(buildTestContainer)
	return testEnded || p.Phase == "Succeeded" || p.Phase == "Failed"
}

func (p BuildPod) succeeded() bool {
	end, testEnded := p.end(buildTestContainer)
	return p.Phase == "Succeeded" || testEnded && end.ExitCode == 0 && p.Phase != "Failed"
}

func (p BuildPod) progress() int {
	switch {
	case p.Phase == "Succeeded" || p.Phase == "Failed":
		return 2
	case p.terminal():
		return 1
	}
	return 0
}

func (p BuildPod) sameEnd(o BuildPod) bool {
	end, ended := p.end(buildTestContainer)
	other, otherEnded := o.end(buildTestContainer)
	end.Message, other.Message = text.StorableReplacement(end.Message), text.StorableReplacement(other.Message)
	return p.Phase == o.Phase && ended == otherEnded && end == other
}

// BuildWatchJobs and BuildWatchPods name the resources that Dispatch watches.
const (
	BuildWatchJobs = "jobs"
	BuildWatchPods = "pods"
)

// BuildWatchQuery selects Dispatch's Jobs or pods on one cluster: each that carries the label.
type BuildWatchQuery struct {
	Resource, Label string
}

// BuildWatchObject is a version of a Job or pod, with the run token of its label. Deleted says
// that the version is the last one before its delete.
type BuildWatchObject struct {
	Deleted        bool
	Version, Token string
	Job            *BuildJob
	Pod            *BuildPod
}

// BuildWatchBatch carries observations and the cursor after them.
type BuildWatchBatch struct {
	Version  string
	Snapshot bool
	Objects  []BuildWatchObject
}

// BuildWatchSource lists and watches the Jobs or pods of one cluster.
type BuildWatchSource interface {
	ListWatch(ctx context.Context, q BuildWatchQuery) (BuildWatchBatch, error)
	Watch(ctx context.Context, q BuildWatchQuery, version string, consume func(BuildWatchBatch) error) error
}

// ErrBuildWatchExpired means that the cluster can no longer resume the watch from its cursor.
var ErrBuildWatchExpired = errors.New("build service: watch cursor expired")

// ErrBuildWatchNotOpened means that a watch ended before its stream opened, so it delivered
// nothing and its cursor still holds.
var ErrBuildWatchNotOpened = errors.New("build service: the watch did not open")

// BuildManager is the manager cluster's Jobs and Workloads in the tester's namespace. Its watch
// gives the changes of the Jobs.
type BuildManager interface {
	BuildWatchSource
	// CreateJob creates job, whose name the API server gives from its generateName, and returns
	// that name and the Job's UID from the create's answer. ErrBuildNoAnswer says that the
	// outcome is unknown.
	CreateJob(ctx context.Context, job json.RawMessage) (name, uid string, err error)
	GetJob(ctx context.Context, name string) (BuildJob, bool, error)
	ListJobs(ctx context.Context, labelKey, labelValue string) ([]BuildJob, error)
	DeleteJob(ctx context.Context, name, uid string) error
	Workload(ctx context.Context, jobUID string) (BuildWorkload, bool, error)
}

// BuildBucket reads the run's objects. A generation of 0 reads the newest generation. A read of
// an object larger than limit bytes downloads nothing and returns ErrBuildObjectTooLarge.
type BuildBucket interface {
	Read(ctx context.Context, object string, generation, limit int64) ([]byte, bool, error)
}

// ErrBuildObjectTooLarge is an object larger than the read's limit.
var ErrBuildObjectTooLarge = errors.New("build service: the object is larger than the read's limit")

// ErrBuildPreconditionFailed is a delete whose UID precondition the manager refused: the Job of
// that name is no longer the one Dispatch read.
var ErrBuildPreconditionFailed = errors.New("build service: the delete's UID precondition failed")
