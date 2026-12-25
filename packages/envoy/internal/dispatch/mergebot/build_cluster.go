package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrBuildNoAnswer is a create whose outcome is unknown: the call sent the Job and got no answer
// that says whether the manager made it.
var ErrBuildNoAnswer = errors.New("build service: the create got no answer")

var errBuildTesterMissing = errors.New("dispatch: merge bot: a build-service staging is in flight and the bot has no build-service tester")

// BuildJob is a Job as the manager or a worker holds it.
type BuildJob struct {
	Name, UID string
	Labels    map[string]string
	CreatedAt time.Time
	// Complete and Failed are the Job's terminal conditions; FailedReason is the Failed reason.
	Complete, Failed bool
	FailedReason     string
}

// BuildWorkload is the Kueue Workload of a manager Job.
type BuildWorkload struct {
	Admitted   bool
	AdmittedAt time.Time
	// Cluster is the worker that the Workload names in status.clusterName.
	Cluster string
}

// BuildContainerEnd is one container's terminated state.
type BuildContainerEnd struct {
	Name     string
	ExitCode int
	Message  string
}

// BuildPod is a pod of a worker Job as Dispatch read it.
type BuildPod struct {
	Name, UID, OwnerUID, Phase string
	// Ended holds each container that has terminated.
	Ended []BuildContainerEnd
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
	// CreateJob creates job and returns its UID from the create's answer. ErrBuildNoAnswer says
	// that the outcome is unknown.
	CreateJob(ctx context.Context, job json.RawMessage) (string, error)
	GetJob(ctx context.Context, name string) (BuildJob, bool, error)
	ListJobs(ctx context.Context, labelKey, labelValue string) ([]BuildJob, error)
	// DeleteJob deletes the Job name with a precondition on its UID.
	DeleteJob(ctx context.Context, name, uid string) error
	Workload(ctx context.Context, jobUID string) (BuildWorkload, bool, error)
}

// BuildWorker is a worker cluster's copies of the manager's Jobs and their pods.
type BuildWorker interface {
	GetJob(ctx context.Context, cluster, name string) (BuildJob, bool, error)
	Pods(ctx context.Context, cluster, jobUID string) ([]BuildPod, error)
}

// BuildObject is one stored object at one generation.
type BuildObject struct {
	Data       []byte
	Generation int64
	// Metadata is the object's custom metadata.
	Metadata map[string]string
}

// BuildBucket reads the run's objects. A generation of 0 reads the newest generation.
type BuildBucket interface {
	Read(ctx context.Context, object string, generation int64) (BuildObject, bool, error)
}

// BuildLost is why a Job, and so its run, has no result.
type BuildLost struct {
	Job, Reason string
}

func (l BuildLost) Error() string { return fmt.Sprintf("job %s is lost: %s", l.Job, l.Reason) }
