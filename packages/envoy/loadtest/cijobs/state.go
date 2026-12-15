package cijobs

import (
	"context"
	"encoding/json"
	"time"
)

const ProvisionalProof = "provisional: no github_installation_list record; the github_rate_reading lines carry no pass boundary"
const MaxPartBytes int64 = 25 << 20
const DefaultPartBytes int64 = 20 << 20

// Reserve the complete transport timeout inside the fixed batch envelope before admitting a read.
const DefaultBatchSeconds = int((maxBatchDuration - ReadTimeout) / time.Second)

type Population struct {
	AppID         string            `json:"app_id"`
	Proof         string            `json:"proof"`
	Complete      bool              `json:"complete"`
	Evidence      []json.RawMessage `json:"evidence"`
	Installations []Installation    `json:"installations"`
	Source        string            `json:"source"`
	SnapshotAt    time.Time         `json:"snapshot_at,omitzero"`
	Snapshot      json.RawMessage   `json:"snapshot,omitempty"`
}
type Installation struct {
	ID           string       `json:"id"`
	Owner        string       `json:"owner"`
	Repositories []Repository `json:"repositories"`
	Listed       bool         `json:"listed"`
	Page         int          `json:"page"`
	Parts        []Part       `json:"parts,omitempty"`
	OpenPart     *Part        `json:"open_part,omitempty"`
	Pace         PaceState    `json:"pace"`
	Seq          uint64       `json:"seq"`
}
type Repository struct {
	Name     string `json:"name"`
	Excluded string `json:"excluded,omitempty"`
}
type Part struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256,omitempty"`
	First    uint64 `json:"seq_from"`
	Last     uint64 `json:"seq_to"`
	Uploaded bool   `json:"uploaded"`
}
type State struct {
	Version            int            `json:"version"`
	Installation       string         `json:"installation"`
	Owner              string         `json:"owner"`
	PopulationProof    string         `json:"population_proof"`
	PopulationComplete bool           `json:"population_complete"`
	WindowStart        time.Time      `json:"window_start"`
	WindowEnd          time.Time      `json:"window_end"`
	DiscoveryStart     time.Time      `json:"discovery_start"`
	Phase              string         `json:"phase"`
	RepoIndex          int            `json:"repo_index"`
	Repositories       []RepoState    `json:"repositories"`
	Pending            []Request      `json:"pending"`
	Seq                uint64         `json:"seq"`
	Parts              []Part         `json:"parts"`
	OpenPart           *Part          `json:"open_part,omitempty"`
	Pace               PaceState      `json:"pace"`
	NextAt             time.Time      `json:"next_at"`
	Done               bool           `json:"done"`
	PodID              string         `json:"pod_id"`
	Unclean            bool           `json:"unclean"`
	CheckpointPending  bool           `json:"checkpoint_pending"`
	RestorePending     bool           `json:"restore_pending"`
	RequestCounts      map[string]int `json:"request_counts,omitempty"`
	ActionsStateCounts map[string]int `json:"actions_state_counts,omitempty"`
	Reread             *RereadScope   `json:"reread,omitempty"`
	charges            *requestCharges
}
type Request struct {
	Purpose           string    `json:"purpose"`
	Page              int       `json:"page"`
	PerPage           int       `json:"per_page,omitempty"`
	TransientFailures int       `json:"transient_failures,omitempty"`
	RunID             int64     `json:"run_id,omitempty"`
	Attempt           int       `json:"attempt,omitempty"`
	From              time.Time `json:"from,omitzero"`
	To                time.Time `json:"to,omitzero"`
	Total             int       `json:"total,omitempty"`
	Rows              int       `json:"rows,omitempty"`
	Pages             []uint64  `json:"pages,omitempty"`
	Environment       string    `json:"environment,omitempty"`
	DeploymentID      int64     `json:"deployment_id,omitempty"`
	SuiteID           int64     `json:"suite_id,omitempty"`
	SHA               string    `json:"sha,omitempty"`
}
type RangeProof struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Total  int       `json:"total_count"`
	Rows   int       `json:"rows"`
	Pages  []uint64  `json:"pages"`
	Proven bool      `json:"proven"`
}
type ReadFailure struct {
	Purpose string `json:"purpose"`
	Seq     uint64 `json:"seq"`
	Call    string `json:"call"`
	Status  int    `json:"status"`
	Cause   string `json:"cause"`
	RunID   int64  `json:"run_id,omitempty"`
	SHA     string `json:"sha,omitempty"`
}
type RepoState struct {
	Repository
	Stage        string         `json:"stage"`
	Unreadable   bool           `json:"unreadable"`
	Failures     []ReadFailure  `json:"failures,omitempty"`
	Environments []string       `json:"reviewer_environments,omitempty"`
	Ranges       []RangeProof   `json:"ranges,omitempty"`
	Runs         []RunState     `json:"runs,omitempty"`
	SettledRuns  int            `json:"settled_runs"`
	Heads        []string       `json:"heads,omitempty"`
	Seed         string         `json:"seed,omitempty"`
	DrawIndex    int            `json:"draw_index"`
	Sample       []HeadState    `json:"sample,omitempty"`
	RefListAt    time.Time      `json:"ref_list_at,omitzero"`
	Roots        []string       `json:"roots,omitempty"`
	HistoryIndex int            `json:"history_index"`
	Histories    []HistoryState `json:"histories,omitempty"`
	Visited      []string       `json:"visited,omitempty"`
	visitedSet   map[string]bool
	runIndex     map[int64]int
	headSet      map[string]bool
}
type RunState struct {
	ID               int64          `json:"id"`
	Attempt          int            `json:"run_attempt"`
	Created          time.Time      `json:"created_at,omitzero"`
	Started          time.Time      `json:"run_started_at,omitzero"`
	Attempts         []AttemptState `json:"attempts"`
	JobsDone         bool           `json:"jobs_done,omitempty"`
	JobPages         []uint64       `json:"job_pages,omitempty"`
	Omitted          bool           `json:"omitted,omitempty"`
	Cause            string         `json:"cause,omitempty"`
	CauseSeq         uint64         `json:"cause_seq,omitempty"`
	ApprovalSeq      []uint64       `json:"approval_pages,omitempty"`
	ApprovalEvidence bool           `json:"approval_evidence,omitempty"`
}
type AttemptState struct {
	Number    int    `json:"number"`
	Jobs      int    `json:"jobs,omitempty"`
	JobsRead  bool   `json:"jobs_read,omitempty"`
	RecordSeq uint64 `json:"record_seq,omitempty"`
}
type HeadState struct {
	SHA        string       `json:"sha"`
	Pages      []uint64     `json:"pages,omitempty"`
	Suites     int          `json:"suites"`
	SuitesSeq  uint64       `json:"suites_seq,omitempty"`
	SuitePages []uint64     `json:"suite_pages,omitempty"`
	SuiteReads []SuiteState `json:"suite_reads,omitempty"`
	SuitesDone bool         `json:"suites_done"`
	CheckIDs   []int64      `json:"check_ids,omitempty"`
	checkSet   map[int64]bool
	suiteIndex map[int64]int
	Truncated  bool `json:"truncated"`
	Omitted    bool `json:"omitted"`
	Done       bool `json:"done"`
}
type Options struct {
	Dir, Installation string
	WindowEnd         time.Time
	PartBytes         int64
	ResumeAfterLimit  bool
	BatchSeconds      int
	MaxCalls          int
	Reread            *RereadScope
}

// RereadScope is an independent one-day collection of named repositories. It shares the
// installation's request-charge ledger and reads Phase A's record sources: environments,
// runs, jobs, attempts, approvals and deployments.
type RereadScope struct {
	Day          time.Time `json:"day"`
	Repositories []string  `json:"repositories"`
}
type UploadOptions struct {
	Dir, Installation string
	Flush, Restore    bool
}
type Batch struct {
	Installation        string    `json:"installation"`
	BatchStart          time.Time `json:"batch_start"`
	BatchEnd            time.Time `json:"batch_end"`
	Calls               int       `json:"calls"`
	ActionsStateAnswers int       `json:"actions_state_answers"`
	Exit                int       `json:"exit"`
	NextAt              time.Time `json:"next_at"`
	DoneRepos           int       `json:"done_repos"`
	Repos               int       `json:"repos"`
	PendingRuns         int       `json:"pending_runs"`
	ReadRuns            int       `json:"read_runs"`
	Remaining           int       `json:"x-ratelimit-remaining"`
	Limit               int       `json:"x-ratelimit-limit"`
}
type Uploader interface {
	Put(context.Context, string, string, bool) error
	Get(context.Context, string) ([]byte, error)
}
type Engine struct {
	Transport Transport
	// ActionsState, when set, answers the reads it holds in place of Transport.
	ActionsState *ActionsState
	Uploader     Uploader
	Now          func() time.Time
	Sleep        func(context.Context, time.Duration) error
	PodID        string
	Log          func(Batch)
	Save         func(string, any) error
}

func StateName(installation string) string { return "ci-collection-state-" + installation + ".json" }
func RereadStateName(installation string) string {
	return "ci-reread-state-" + installation + ".json"
}
func (s *State) fileName() string {
	if s.Reread != nil {
		return RereadStateName(s.Installation)
	}
	return StateName(s.Installation)
}
func (s *State) partPrefix() string {
	if s.Reread != nil {
		return "ci-reread-" + s.Installation
	}
	return "ci-raw-" + s.Installation
}

type Census struct {
	Installation  string         `json:"installation"`
	Repositories  int            `json:"repositories"`
	WithRuns      int            `json:"repositories_with_runs"`
	Runs          int            `json:"window_runs"`
	Calls         map[string]int `json:"estimated_calls"`
	MeasuredCalls map[string]int `json:"measured_calls"`
	Hours         float64        `json:"hours_at_twenty_percent"`
	Assumptions   []string       `json:"assumptions"`
}

type HistoryState struct {
	Root   string   `json:"root"`
	Pages  []uint64 `json:"pages,omitempty"`
	Nodes  []string `json:"nodes,omitempty"`
	Done   bool     `json:"done"`
	Cached bool     `json:"cached"`
	Failed bool     `json:"failed"`
}
type SuiteState struct {
	ID         int64    `json:"id"`
	Pages      []uint64 `json:"pages,omitempty"`
	Total      int      `json:"total_count"`
	Rows       int      `json:"rows"`
	Done       bool     `json:"done"`
	ShortFinal bool     `json:"short_final"`
}
