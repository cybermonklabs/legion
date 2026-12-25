package mergebot

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// The kinds of the build-service tester's journal events. The journal is append-only: each event
// is written once and never changes.
const (
	// BuildJobIntent is written before each create: the Job's name, the run token that the Job
	// carries as a label, its role and part.
	BuildJobIntent = "job_intent"
	// BuildJobCreated binds the manager Job's UID from the create's answer.
	BuildJobCreated = "job_created"
	// BuildJobUnknown is a create whose outcome is unknown. A Job of that name and token is not
	// Dispatch's, so its run has no result, and Dispatch never deletes it.
	BuildJobUnknown = "job_create_unknown"
	// BuildJobAdmitted records the Workload's admission and the worker it names.
	BuildJobAdmitted = "job_admitted"
	// BuildJobWorker binds the UID of the worker's copy of the Job, after its token was checked.
	BuildJobWorker = "job_worker"
	// BuildPodSeen is Dispatch's own witness of a pod of the worker Job: name, UID and owner UID.
	BuildPodSeen = "pod_seen"
	// BuildPodEnd is a pod's end, recorded before Kueue deletes the pod: phase, the end of each
	// container, with its exit code and termination message.
	BuildPodEnd = "pod_end"
	// BuildJobLost says why a Job has no result.
	BuildJobLost = "job_lost"
	// BuildJobDeleted records a delete that Dispatch sent, with the UID of its precondition.
	BuildJobDeleted = "job_deleted"
	// BuildRefusal is a delete or cancel that Dispatch refused because the Job is not its own.
	BuildRefusal = "refusal"
	// BuildResult is the run's result when it reaches one: passed, failed, or none with its reason.
	BuildResult = "result"
)

// Roles of a build-service Job.
const (
	BuildRolePlan = "plan"
	BuildRolePart = "part"
)

// BuildEvent is one event of the build-service tester's journal. Repo, Staging and Push name the
// run; a refusal can name no run.
type BuildEvent struct {
	Repo    string
	Staging uuid.UUID
	Push    int
	Kind    string
	Job     string
	Token   string            `json:",omitempty"`
	Role    string            `json:",omitempty"`
	Part    int               `json:",omitempty"`
	Arch    string            `json:",omitempty"`
	UID     string            `json:",omitempty"`
	Worker  string            `json:",omitempty"`
	Pod     *BuildPod         `json:",omitempty"`
	Reason  string            `json:",omitempty"`
	Result  string            `json:",omitempty"`
	Labels  map[string]string `json:",omitempty"`
	At      time.Time
}

// BuildJournal is the build-service tester's journal.
type BuildJournal interface {
	AppendBuildEvent(ctx context.Context, e BuildEvent) error
	// BuildEvents is every event of one run, in the order of their writes.
	BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]BuildEvent, error)
	// BuildJobEvents is every event that names the Job name, in the order of their writes.
	BuildJobEvents(ctx context.Context, repo, job string) ([]BuildEvent, error)
}

// buildJobState is one Job as the journal holds it.
type buildJobState struct {
	name, token, role, arch string
	part                    int
	created                 bool
	uid                     string
	unknown                 bool
	createdAt               time.Time
	admitted                bool
	admittedAt              time.Time
	worker                  string
	workerUID               string
	pods                    map[string]BuildPod // by pod UID, the last state recorded
	podOrder                []string
	ended                   map[string]bool // pod UIDs whose end is recorded
	lost                    string
	deleted                 bool
}

// buildRunState is one run as the journal holds it.
type buildRunState struct {
	jobs  map[string]*buildJobState
	order []string
	// lost is the run's first loss, in the order of the journal: the Job and why.
	lost string
}

func (r buildRunState) plan() *buildJobState {
	for _, name := range r.order {
		if j := r.jobs[name]; j.role == BuildRolePlan {
			return j
		}
	}
	return nil
}

func (r buildRunState) parts() []*buildJobState {
	var parts []*buildJobState
	for _, name := range r.order {
		if j := r.jobs[name]; j.role == BuildRolePart {
			parts = append(parts, j)
		}
	}
	return parts
}

func foldBuildEvents(events []BuildEvent) buildRunState {
	r := buildRunState{jobs: map[string]*buildJobState{}}
	for _, e := range events {
		if e.Kind == BuildRefusal || e.Kind == BuildResult {
			continue
		}
		j := r.jobs[e.Job]
		if j == nil {
			if e.Kind != BuildJobIntent {
				continue
			}
			j = &buildJobState{name: e.Job, pods: map[string]BuildPod{}, ended: map[string]bool{}}
			r.jobs[e.Job] = j
			r.order = append(r.order, e.Job)
		}
		switch e.Kind {
		case BuildJobIntent:
			j.token, j.role, j.part, j.arch = e.Token, e.Role, e.Part, e.Arch
		case BuildJobCreated:
			j.created, j.uid, j.createdAt = true, e.UID, e.At
		case BuildJobUnknown:
			j.unknown = true
		case BuildJobAdmitted:
			j.admitted, j.admittedAt, j.worker = true, e.At, e.Worker
		case BuildJobWorker:
			j.workerUID = e.UID
		case BuildPodSeen, BuildPodEnd:
			if e.Pod == nil {
				continue
			}
			if _, seen := j.pods[e.Pod.UID]; !seen {
				j.podOrder = append(j.podOrder, e.Pod.UID)
			}
			j.pods[e.Pod.UID] = *e.Pod
			if e.Kind == BuildPodEnd {
				j.ended[e.Pod.UID] = true
			}
		case BuildJobLost:
			if j.lost == "" {
				j.lost = e.Reason
			}
			if r.lost == "" {
				r.lost = fmt.Sprintf("job %s is lost: %s", e.Job, e.Reason)
			}
		case BuildJobDeleted:
			j.deleted = true
		}
	}
	return r
}
