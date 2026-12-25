package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrBuildNoAnswer is a create whose outcome is unknown: the call sent the Job and got no answer
// that says whether the manager made it.
var ErrBuildNoAnswer = errors.New("build service: the create got no answer")

var errBuildTesterMissing = errors.New("dispatch: merge bot: the build-service tester is chosen and the bot has no build-service tester; no staging starts on GitHub in its place")

// BuildJob is a Job as the manager or a worker holds it.
type BuildJob struct {
	Name, UID        string
	Labels           map[string]string
	CreatedAt        time.Time
	Complete, Failed bool
	FailedReason     string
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

// BuildPod is a pod of a worker Job as Dispatch read it.
type BuildPod struct {
	Name     string              `json:"name"`
	UID      string              `json:"uid"`
	OwnerUID string              `json:"owner_uid"`
	Phase    string              `json:"phase"`
	Ended    []BuildContainerEnd `json:"ended"`
}

func (p BuildPod) end(container string) (BuildContainerEnd, bool) {
	for _, c := range p.Ended {
		if c.Name == container {
			return c, true
		}
	}
	return BuildContainerEnd{}, false
}

// BuildManager is the manager cluster's Jobs and Workloads in the tester's namespace.
type BuildManager interface {
	// CreateJob creates job, whose name the API server gives from its generateName, and returns
	// that name and the Job's UID from the create's answer. ErrBuildNoAnswer says that the
	// outcome is unknown.
	CreateJob(ctx context.Context, job json.RawMessage) (name, uid string, err error)
	GetJob(ctx context.Context, name string) (BuildJob, bool, error)
	ListJobs(ctx context.Context, labelKey, labelValue string) ([]BuildJob, error)
	DeleteJob(ctx context.Context, name, uid string) error
	Workload(ctx context.Context, jobUID string) (BuildWorkload, bool, error)
}

// BuildWorker is a worker cluster's copies of the manager's Jobs and their pods.
type BuildWorker interface {
	GetJob(ctx context.Context, cluster, name string) (BuildJob, bool, error)
	Pods(ctx context.Context, cluster, jobUID string) ([]BuildPod, error)
}

// ErrBuildWorkerUnavailable means no client is configured for the admitted worker.
var ErrBuildWorkerUnavailable = errors.New("build service: no endpoint for worker")

// BuildObject is one stored object at one generation.
type BuildObject struct {
	Data       []byte
	Generation int64
}

// BuildBucket reads the run's objects. A generation of 0 reads the newest generation. A read of
// an object larger than limit bytes downloads nothing and returns ErrBuildObjectTooLarge.
type BuildBucket interface {
	Read(ctx context.Context, object string, generation, limit int64) (BuildObject, bool, error)
}

// ErrBuildObjectTooLarge is an object larger than the read's limit.
var ErrBuildObjectTooLarge = errors.New("build service: the object is larger than the read's limit")

// ErrBuildPreconditionFailed is a delete whose UID precondition the manager refused: the Job of
// that name is no longer the one Dispatch read.
var ErrBuildPreconditionFailed = errors.New("build service: the delete's UID precondition failed")
