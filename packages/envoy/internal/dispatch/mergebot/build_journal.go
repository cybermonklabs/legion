package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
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
	// BuildJobAdmitted records the manager Workload's admission time and worker.
	BuildJobAdmitted = "job_admitted"
	// BuildJobWorker binds the name and UID of the worker's copy of the Job.
	BuildJobWorker = "job_worker"
	// BuildPodSeen is Dispatch's witness of a worker Job's pod, including its name, UID and owner.
	BuildPodSeen = "pod_seen"
	// BuildPodEnd records a worker pod's phase and container ends before cleanup.
	BuildPodEnd = "pod_end"
	// BuildJobLost says why a Job has no result.
	BuildJobLost = "job_lost"
	// BuildJobRefused says why Dispatch refused a Job that the manager placed on a cluster that is
	// not one of its workers. The run has no result, as for a lost Job.
	BuildJobRefused = "job_refused"
	// BuildJobDeleted records a delete that Dispatch sent, with the UID of its precondition.
	BuildJobDeleted = "job_deleted"
	// BuildRefusal is a delete or cancel that Dispatch refused because the Job is not its own.
	BuildRefusal = "refusal"
	// BuildResult is the run's result when it reaches one: passed, failed, or none with its reason.
	BuildResult = "result"
	// BuildEvidence is one Job's evidence that a result took: its manifest's digest, each object
	// with its generation and digest, and a part's Bazel exit.
	BuildEvidence   = "evidence"
	BuildMainIntent = "main_intent"
	// BuildPartsHeld says that the run starts to hold part Jobs back because the tester's running
	// part Jobs fill MaxRunningParts: the count it read, the cap and the parts left to send.
	BuildPartsHeld = "parts_held"
	// BuildPlanningReadRefused says that the bucket refused a read of the objects of a held run's
	// planning Job of Role, its plan Job or its inventory Job, and that no refused read of that Job's
	// objects since their last good read came before it: the count from which refused reads lose
	// the run EndGrace later starts at its time.
	BuildPlanningReadRefused = "planning_read_refused"
	// BuildPlanningReadAnswered says that a read of the objects of the run's planning Job of Role
	// answered after a refused read, in any process, and ends that Job's count.
	BuildPlanningReadAnswered = "planning_read_answered"
)

// BuildEventKinds is every kind the journal stores, which its column's check lists.
var BuildEventKinds = []string{
	BuildJobIntent, BuildJobCreated, BuildJobUnknown, BuildJobAdmitted, BuildJobWorker,
	BuildPodSeen, BuildPodEnd, BuildJobLost, BuildJobRefused, BuildJobDeleted, BuildRefusal, BuildResult, BuildEvidence, BuildMainIntent,
	BuildPartsHeld, BuildPlanningReadRefused, BuildPlanningReadAnswered,
}

// BuildStartKinds are the kinds that show that a Job of a push started: the manager admitted it, or
// a worker holds a copy of it or a pod of it. A stalled end refuses a push whose journal holds one
// (mergebotstore.Store.EndStalledStaging), and the store writes each of them for a staging in flight
// only while no end holds the staging's row.
var BuildStartKinds = []string{BuildJobAdmitted, BuildJobWorker, BuildPodSeen, BuildPodEnd}

// BuildObjectRef is one object of a Job's manifest.
type BuildObjectRef struct {
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
}

// BuildFailedPart is a failed part's evidence as a result event keeps it, so a restart replays it.
type BuildFailedPart struct {
	Job         string             `json:"job"`
	File        *FailedTargetsFile `json:"file,omitempty"`
	DecodeError string             `json:"decode_error,omitempty"`
}

// BuildRunRef identifies one accepted launch in the build-service journal.
type BuildRunRef struct {
	Staging uuid.UUID `json:"staging"`
	Push    int       `json:"push"`
}

func (r BuildRunRef) valid() bool { return r.Staging != uuid.Nil && r.Push > 0 }

// Roles of a build-service Job.
const (
	BuildRolePlan      = "plan"
	BuildRoleInventory = "inventory"
	BuildRolePart      = "part"
)

// BuildEvent is one event of the build-service tester's journal. Repo, Staging and Push name the
// run; a refusal can name no run.
type BuildEvent struct {
	Repo                string
	Staging             uuid.UUID
	Push                int
	Kind                string
	Job                 string
	Name                string            `json:",omitempty"`
	Token               string            `json:",omitempty"`
	Role                string            `json:",omitempty"`
	Part                int               `json:",omitempty"`
	Arch                string            `json:",omitempty"`
	UID                 string            `json:",omitempty"`
	Worker              string            `json:",omitempty"`
	Pod                 *BuildPod         `json:",omitempty"`
	Reason              string            `json:",omitempty"`
	Result              string            `json:",omitempty"`
	Labels              map[string]string `json:",omitempty"`
	Digest              string            `json:",omitempty"`
	Objects             []BuildObjectRef  `json:",omitempty"`
	GroupExit           string            `json:",omitempty"`
	FailedParts         []BuildFailedPart `json:",omitempty"`
	Cause               *Cause            `json:",omitempty"`
	TargetReportsDigest string            `json:"target_reports_digest,omitempty"`
	MainCommit          string            `json:"main_commit,omitempty"`
	MainBase            string            `json:"main_base,omitempty"`
	MainTree            string            `json:"main_tree,omitempty"`
	MissingTestOutput   string            `json:"missing_test_output,omitempty"`
	At                  time.Time
	RecordedAt          time.Time `json:"-"`

	FailedTargetsURL   string `json:",omitempty"`
	MainFailureWritten bool   `json:",omitempty"`

	// PlanParts, on a part Job's intent, is the number of parts of the plan it belongs to.
	PlanParts int             `json:"plan_parts,omitempty"`
	Platforms *BuildPlatforms `json:"platforms,omitempty"`
	// Running, MaxRunningParts and Waiting, on parts_held, are the tester's running part Jobs that
	// the hold counted, the cap and the run's parts left to send.
	Running         int             `json:"running,omitempty"`
	MaxRunningParts int             `json:"max_running_parts,omitempty"`
	Waiting         int             `json:"waiting,omitempty"`
	Limits          *BuildJobLimits `json:"limits,omitempty"`
}

// BuildJobLimits are the limits a Job was created under, which its intent records: the admission
// limit, the deadline (activeDeadlineSeconds) and the end grace. A bot counts a started build's test
// limit from each Job's own limits, whatever its own settings, or where it has no build tester.
type BuildJobLimits struct {
	AdmitLimit time.Duration `json:"admit_limit"`
	Deadline   time.Duration `json:"deadline"`
	EndGrace   time.Duration `json:"end_grace"`
}

// MarshalJSON writes the event as the journal keeps it. The journal is PostgreSQL jsonb, which
// holds no U+0000, and a container's termination message or a test's log can carry one, so each NUL
// in the event's text is written as U+FFFD (nuljson.WithoutNul).
func (e BuildEvent) MarshalJSON() ([]byte, error) {
	type fields BuildEvent
	encoded, err := json.Marshal(fields(e))
	if err != nil {
		return nil, err
	}
	return nuljson.WithoutNul(encoded), nil
}

var ErrBuildJobIntentExists = errors.New("the plan or part already has a build job intent")

// ErrBuildRunEnded is a Job intent or create that the journal refused because its push's run
// ended: the push's lost work is stored, a newer push replaced it, or its staging ended. A Job of
// that push would run beside the next push's, or after its staging.
var ErrBuildRunEnded = errors.New("build service: the push's run ended, so no Job of it starts")

// BuildJournal is the build-service tester's journal.
type BuildJournal interface {
	AppendBuildEvent(ctx context.Context, e BuildEvent) error
	BuildEvents(ctx context.Context, repo string, staging uuid.UUID, push int) ([]BuildEvent, error)
	BuildJobEvents(ctx context.Context, repo, name string) ([]BuildEvent, error)
	RecordBuildCause(ctx context.Context, e BuildEvent) (Cause, error)
	UnfinishedBuildIntents(ctx context.Context) ([]BuildEvent, error)
	TryBuildSend(ctx context.Context, send func(context.Context) error) (bool, error)
}

type buildJobState struct {
	name, jobName, token, role, arch string
	part                             int
	created                          bool
	uid                              string
	unknown                          bool
	createdAt                        time.Time
	intentAt                         time.Time
	limits                           *BuildJobLimits
	admitted                         bool
	admittedAt                       time.Time
	worker                           string
	workerJobs                       map[string]map[string]bool
	workerPods                       map[string][]buildObservedPod
	lost                             string
	deleted                          bool
	// planParts is the number of parts of the plan a part Job belongs to, where its intent says.
	planParts int
	platforms *BuildPlatforms
}

func (j *buildJobState) submittedPlatforms(settings BuildSettings) BuildPlatforms {
	if j.platforms == nil {
		return settings.platforms()
	}
	return *j.platforms
}

type buildObservedPod struct {
	BuildPod
	ended bool
}

type buildRunState struct {
	jobs   map[string]*buildJobState
	order  []string
	lost   string
	lostAt time.Time
	// held says that the run's last parts_held event follows its last part Job's intent.
	held bool
	// planningRefusedAt is, for each planning Job's role, the time of the first refused read of the
	// Job's objects since their last good read.
	planningRefusedAt map[string]time.Time
}

// buildPartsLeft says whether the plan may have parts that the run's part Jobs leave out: where a
// part's intent gives the plan's number of parts, whether the run holds fewer part Jobs.
func buildPartsLeft(parts []*buildJobState) bool {
	for _, j := range parts {
		if j.planParts > 0 {
			return len(parts) < j.planParts
		}
	}
	return true
}

func (r buildRunState) plan() *buildJobState { return r.first(BuildRolePlan) }

func (r buildRunState) inventory() *buildJobState { return r.first(BuildRoleInventory) }

func (r buildRunState) first(role string) *buildJobState {
	for _, name := range r.order {
		if j := r.jobs[name]; j.role == role {
			return j
		}
	}
	return nil
}

func (r buildRunState) planned() []*buildJobState {
	return append([]*buildJobState{r.plan(), r.inventory()}, r.parts()...)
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
		if e.Kind == BuildRefusal || e.Kind == BuildResult || e.Kind == BuildEvidence {
			continue
		}
		switch e.Kind {
		case BuildPartsHeld:
			r.held = true
			continue
		case BuildPlanningReadRefused:
			if r.planningRefusedAt == nil {
				r.planningRefusedAt = map[string]time.Time{}
			}
			if _, refused := r.planningRefusedAt[e.Role]; !refused {
				r.planningRefusedAt[e.Role] = e.At
			}
			continue
		case BuildPlanningReadAnswered:
			delete(r.planningRefusedAt, e.Role)
			continue
		}
		j := r.jobs[e.Job]
		if j == nil {
			if e.Kind != BuildJobIntent {
				continue
			}
			j = &buildJobState{name: e.Job}
			r.jobs[e.Job] = j
			r.order = append(r.order, e.Job)
		}
		switch e.Kind {
		case BuildJobIntent:
			j.token, j.role, j.part, j.arch, j.planParts, j.platforms = e.Token, e.Role, e.Part, e.Arch, e.PlanParts, e.Platforms
			j.intentAt, j.limits = e.At, e.Limits
			r.held = r.held && e.Role != BuildRolePart
		case BuildJobCreated:
			j.created, j.jobName, j.uid, j.createdAt = true, e.Name, e.UID, e.At
		case BuildJobUnknown:
			j.unknown = true
		case BuildJobAdmitted:
			j.admitted, j.admittedAt, j.worker = true, e.At, e.Worker
		case BuildJobWorker:
			if j.workerJobs == nil {
				j.workerJobs = make(map[string]map[string]bool)
			}
			if j.workerJobs[e.Worker] == nil {
				j.workerJobs[e.Worker] = make(map[string]bool)
			}
			j.workerJobs[e.Worker][e.UID] = true
		case BuildPodSeen, BuildPodEnd:
			if e.Pod == nil {
				continue
			}
			if j.workerPods == nil {
				j.workerPods = make(map[string][]buildObservedPod)
			}
			pod := buildObservedPod{BuildPod: *e.Pod, ended: e.Kind == BuildPodEnd}
			pods := j.workerPods[e.Worker]
			index := slices.IndexFunc(pods, func(p buildObservedPod) bool { return p.UID == pod.UID })
			if index < 0 {
				j.workerPods[e.Worker] = append(pods, pod)
			} else if !pods[index].ended || pod.ended {
				pods[index] = pod
			}
		case BuildJobLost, BuildJobRefused:
			if j.lost == "" {
				j.lost = e.Reason
			}
			if r.lost == "" {
				verdict := "lost"
				if e.Kind == BuildJobRefused {
					verdict = "refused"
				}
				r.lost = fmt.Sprintf("job %s is %s: %s", e.Job, verdict, e.Reason)
				r.lostAt = e.At
			}
		case BuildJobDeleted:
			j.deleted = true
		}
	}
	return r
}
