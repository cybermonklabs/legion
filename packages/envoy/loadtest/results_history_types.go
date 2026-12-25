package main

import (
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	resultsHistoryPlanFile    = "results-history-plan.json"
	resultsHistoryFeedFile    = "results-history-feed.json"
	resultsHistoryFillFile    = "results-history-fill.json"
	resultsHistoryWindowFile  = "results-history-window.json"
	resultsHistoryWrittenFile = "results-history-written.json"
	resultsHistoryAnswersFmt  = "results-history-answers-%s.json"
	resultsHistorySchema      = 1
)

const (
	historyClassFed     = "fed"
	historyClassFill    = "fill"
	historyClassLeftOut = "left_out"
)

const (
	historyCaptureBefore = "before"
	historyCaptureHead   = "head"
	historyCaptureMain   = "main"
)

const (
	historyUserAgentPrefix = "loadgen-results-history/"
	historyReadComplete    = "complete"
	historyReadStale       = "stale"
	historyReadWithheld    = "withheld"
	historyReadCapture     = "capture"
	historyReadMoved       = "moved"
	historyReadSide        = "side"
)

const (
	historyResultAtHead       = "at_head"
	historyResultHoldsMerge   = "holds_merge"
	historyResultLacksMerge   = "lacks_merge"
	historyResultBeforeMerge  = "before_merge_event"
	historyResultAfterMerge   = "after_merge_event"
	historyResultOffBranch    = "off_branch"
	historyResultStaleNo      = "stale_no"
	historyResultRefusedWrite = "refused_write"
	historyResultMoveOwn      = "move_own"
	historyResultSideOwn      = "side_own"
	historyResultLatePush     = "late_push"
)

const (
	historyStepMerge     = "merge"
	historyStepPush      = "push"
	historyStepForced    = "forced_push"
	historyStepLatePush  = "late_push"
	historyStepBasePush  = "base_push"
	historyStepResult    = "result"
	historyStepStaleOpen = "stale_probe"
)

type resultsHistoryPlan struct {
	Schema             int                 `json:"schema"`
	Seed               uint64              `json:"seed"`
	Heads              []historyHead       `json:"heads"`
	History            githubfake.History  `json:"history"`
	Verification       string              `json:"verification"`
	Checks             historyChecks       `json:"checks"`
	Issues             []historyIssue      `json:"issues"`
	LeftOut            historyLeftOut      `json:"left_out"`
	Written            *historyWritten     `json:"written,omitempty"`
	WrittenWhy         string              `json:"written_why,omitempty"`
	Watches            []githubfake.Rule   `json:"watches"`
	CISubjects         []historyCISubject  `json:"ci_subjects"`
	CISubjectsExcluded []historyCIExcluded `json:"ci_subjects_excluded"`
	SideBase           *historySideBase    `json:"side_base,omitempty"`
	SideBasesNotMoved  []historySideBase   `json:"side_bases_not_moved"`
	Prewindow          historyPrewindow    `json:"prewindow"`
	Window             []historyStep       `json:"window"`
	Counts             historyPlanCounts   `json:"counts"`
}

type historyChecks struct {
	CI          string `json:"ci"`
	CIRun       string `json:"ci_run"`
	BeforeMerge string `json:"before_merge"`
	AfterMerge  string `json:"after_merge"`
}

type historyHead struct {
	Repo        string `json:"repo"`
	Number      int    `json:"number"`
	SHA         string `json:"sha"`
	State       string `json:"state"`
	IssueKey    string `json:"issue_key,omitempty"`
	IssueClosed bool   `json:"issue_closed,omitempty"`
	BaseRef     string `json:"base_ref"`
	Class       string `json:"class"`
	CheckRuns   int    `json:"check_runs"`
	Whole       bool   `json:"whole"`
}

type historyIssue struct {
	Key      string `json:"key"`
	Class    string `json:"class"`
	Repo     string `json:"repo"`
	Pulls    []int  `json:"pulls"`
	Document bool   `json:"document,omitempty"`
	CI       bool   `json:"ci,omitempty"`
	Complete bool   `json:"complete,omitempty"`
	Stale    bool   `json:"stale,omitempty"`
	Moved    bool   `json:"moved,omitempty"`
	Withheld bool   `json:"withheld,omitempty"`
	Written  bool   `json:"written,omitempty"`
	Capture  bool   `json:"capture,omitempty"`
}

type historyLeftOut struct {
	ReadAt   time.Time      `json:"read_at,omitzero"`
	Rule     string         `json:"rule"`
	Issues   int            `json:"issues"`
	Eligible int            `json:"eligible"`
	Refused  map[string]int `json:"refused"`
}

type historyWritten struct {
	Key             string    `json:"key,omitempty"`
	Repo            string    `json:"repo,omitempty"`
	Number          int       `json:"number,omitempty"`
	Title           string    `json:"title,omitempty"`
	HeadRef         string    `json:"head_ref,omitempty"`
	BaseRef         string    `json:"base_ref,omitempty"`
	SHA             string    `json:"sha,omitempty"`
	Commits         []string  `json:"commits,omitempty"`
	MergeCommit     string    `json:"merge_commit,omitempty"`
	Filler          string    `json:"filler,omitempty"`
	MergedAt        time.Time `json:"merged_at,omitzero"`
	ClosedAt        time.Time `json:"closed_at,omitzero"`
	CheckedAt       time.Time `json:"checked_at,omitzero"`
	AttributionRule int       `json:"attribution_rule,omitempty"`
}

type historyWrittenRecord struct {
	Schema     int       `json:"schema"`
	WrittenAt  time.Time `json:"written_at"`
	Error      string    `json:"error,omitempty"`
	Project    string    `json:"project,omitempty"`
	ArtifactID string    `json:"artifact_id,omitempty"`
	Checks     []string  `json:"checks,omitempty"`
	historyWritten
}

type historyCISubject struct {
	Issue string `json:"issue"`
	Check string `json:"check"`
	Repo  string `json:"repo"`
	SHA   string `json:"sha"`
}

type historyCIExcluded struct {
	Repo   string `json:"repo"`
	SHA    string `json:"sha"`
	Number int    `json:"number"`
	Reason string `json:"reason"`
}

type historySideBase struct {
	Repo   string `json:"repo"`
	Base   string `json:"base"`
	Number int    `json:"number,omitempty"`
	Issue  string `json:"issue,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type historyEvent struct {
	Kind        string    `json:"kind"`
	Action      string    `json:"action,omitempty"`
	Repo        string    `json:"repo"`
	Number      int       `json:"number,omitempty"`
	Ref         string    `json:"ref,omitempty"`
	Before      string    `json:"before,omitempty"`
	After       string    `json:"after,omitempty"`
	Commits     []string  `json:"commits,omitempty"`
	Forced      bool      `json:"forced,omitempty"`
	HeadSHA     string    `json:"head_sha,omitempty"`
	BaseSHA     string    `json:"base_sha,omitempty"`
	Merged      bool      `json:"merged,omitempty"`
	MergeCommit string    `json:"merge_commit,omitempty"`
	At          time.Time `json:"at,omitzero"`
}

type historyResult struct {
	Issue   string           `json:"issue"`
	Repo    string           `json:"repo,omitempty"`
	Number  int              `json:"number,omitempty"`
	Check   string           `json:"check"`
	Commit  string           `json:"commit"`
	Verdict string           `json:"verdict"`
	Kind    string           `json:"kind"`
	Carried string           `json:"carried,omitempty"`
	Merge   string           `json:"merge,omitempty"`
	Refuse  *githubfake.Rule `json:"refuse,omitempty"`
}

type historyPrewindow struct {
	CIHeads []historyCIHead `json:"ci_heads"`
	Events  []historyEvent  `json:"events"`
	Results []historyResult `json:"results"`
}

type historyCIHead struct {
	Repo   string `json:"repo"`
	SHA    string `json:"sha"`
	Number int    `json:"number"`
}

type historyStep struct {
	At     float64          `json:"at"`
	Kind   string           `json:"kind"`
	Move   *githubfake.Move `json:"move,omitempty"`
	Rule   *githubfake.Rule `json:"rule,omitempty"`
	Events []historyEvent   `json:"events,omitempty"`
	Result *historyResult   `json:"result,omitempty"`
	Own    *historyResult   `json:"own,omitempty"`
	Issues []string         `json:"issues,omitempty"`
	After  string           `json:"after,omitempty"`
}

type historyPlanCounts struct {
	SeededHeads    int            `json:"seeded_heads"`
	WholeHeads     int            `json:"whole_heads"`
	Runs           int            `json:"runs"`
	Events         map[string]int `json:"events"`
	FedHeads       int            `json:"fed_heads"`
	FillHeads      int            `json:"fill_heads"`
	LeftOutHeads   int            `json:"left_out_heads"`
	LeftOutIssues  int            `json:"left_out_issues"`
	LeftOutWritten int            `json:"left_out_written"`
	BranchMoves    int            `json:"branch_moves"`
	LatePushes     int            `json:"late_pushes"`
	Results        map[string]int `json:"results"`
	Issues         int            `json:"issues"`
	ClosedIssues   int            `json:"closed_issues"`
	CompleteIssues int            `json:"complete_issues"`
	MovedIssues    int            `json:"moved_issues"`
	StaleIssues    int            `json:"stale_issues"`
	CaptureIssues  int            `json:"capture_issues"`
	Watches        int            `json:"watches"`
	Commits        int            `json:"commits"`
}

type historyFeedRecord struct {
	Schema        int                    `json:"schema"`
	Started       time.Time              `json:"started"`
	Ended         time.Time              `json:"ended"`
	CIMadeAt      time.Time              `json:"ci_made_at"`
	HistoryTold   int                    `json:"history_told"`
	WatchesArmed  int                    `json:"watches_armed"`
	Written       []string               `json:"written"`
	WrittenError  string                 `json:"written_error,omitempty"`
	Deliveries    map[string]historySent `json:"deliveries"`
	Verifications historySent            `json:"verifications"`
	Results       []historyWrite         `json:"results"`
	Settled       time.Duration          `json:"settled"`
}

type historySent struct {
	Sent     int            `json:"sent"`
	Answered map[string]int `json:"answered"`
}

type historyWrite struct {
	Result   historyResult `json:"result"`
	Recorded bool          `json:"recorded"`
	Tries    []historyTry  `json:"tries"`
}

type historyTry struct {
	At         time.Time `json:"at"`
	Status     int       `json:"status"`
	Code       string    `json:"code,omitempty"`
	RetryAfter string    `json:"retry_after,omitempty"`
}

type historyWindowRecord struct {
	Schema          int                              `json:"schema"`
	Started         time.Time                        `json:"started"`
	Ended           time.Time                        `json:"ended"`
	Steps           []historyStepRun                 `json:"steps"`
	Results         []historyWrite                   `json:"results"`
	Reads           []historyRead                    `json:"reads"`
	Rules           map[string]githubfake.RuleCounts `json:"rules"`
	Moves           []githubfake.MoveRecord          `json:"moves"`
	LatePush        *historyLatePush                 `json:"late_push,omitempty"`
	Requests        []githubfake.RequestRecord       `json:"requests"`
	RequestsUnread  string                           `json:"requests_unread,omitempty"`
	RequestsFrom    int64                            `json:"requests_from,omitempty"`
	RequestsSeq     int64                            `json:"requests_seq,omitempty"`
	RequestsDropped int64                            `json:"requests_dropped,omitempty"`
	Skew            []historySkew                    `json:"skew"`
}

type historyStepRun struct {
	Kind       string         `json:"kind"`
	Planned    time.Duration  `json:"planned"`
	At         time.Time      `json:"at"`
	Told       bool           `json:"told"`
	Repo       string         `json:"repo,omitempty"`
	Branch     string         `json:"branch,omitempty"`
	Tip        string         `json:"tip,omitempty"`
	PushedAt   time.Time      `json:"pushed_at,omitzero"`
	StoredAt   time.Time      `json:"stored_at,omitzero"`
	Deliveries map[string]int `json:"deliveries,omitempty"`
	Error      string         `json:"error,omitempty"`
}

type historyLatePush struct {
	Repo        string              `json:"repo"`
	Branch      string              `json:"branch"`
	Before      string              `json:"before"`
	After       string              `json:"after"`
	DeliveredAt time.Time           `json:"delivered_at,omitzero"`
	Answer      string              `json:"answer"`
	Tips        []historyTipReading `json:"tips"`
}

type historyTipReading struct {
	At    time.Time `json:"at"`
	Tip   string    `json:"tip,omitempty"`
	Error string    `json:"error,omitempty"`
}

type historySkew struct {
	Source   string    `json:"source"`
	Sent     time.Time `json:"sent"`
	Answered time.Time `json:"answered,omitzero"`
	Date     time.Time `json:"date,omitzero"`
	Error    string    `json:"error,omitempty"`
}

type historyStaleState struct {
	At           time.Time `json:"at"`
	Tip          string    `json:"tip,omitempty"`
	Row          bool      `json:"row"`
	OnBranch     *bool     `json:"on_branch,omitempty"`
	ComparedTip  string    `json:"compared_tip,omitempty"`
	UnreadReason string    `json:"unread_reason,omitempty"`
	Error        string    `json:"error,omitempty"`
}

const (
	historyRouteV1 = "v1"
	historyRouteV2 = "v2"
)

type historyAnswers struct {
	Schema          int                        `json:"schema"`
	Label           string                     `json:"label"`
	Build           string                     `json:"build"`
	At              time.Time                  `json:"at"`
	Issues          []historyIssueAnswers      `json:"issues"`
	Reads           []historyRead              `json:"reads"`
	Requests        []githubfake.RequestRecord `json:"requests,omitempty"`
	RequestsDropped int64                      `json:"requests_dropped,omitempty"`
	RequestsFrom    int64                      `json:"requests_from,omitempty"`
}

type historyIssueAnswers struct {
	Key    string                        `json:"key"`
	Class  string                        `json:"class"`
	Routes map[string]historyRouteAnswer `json:"routes"`
}

type historyRouteAnswer struct {
	Status     int            `json:"status"`
	ParseError string         `json:"parse_error,omitempty"`
	Checks     []historyCheck `json:"checks"`
}

type historyRead struct {
	ID          int64               `json:"id"`
	Class       string              `json:"class"`
	Route       string              `json:"route"`
	Issue       string              `json:"issue"`
	At          time.Time           `json:"at"`
	Status      int                 `json:"status"`
	ElapsedMS   float64             `json:"elapsed_ms"`
	NotKnown    int                 `json:"not_known"`
	Reasons     []string            `json:"reasons,omitempty"`
	Answer      *historyRouteAnswer `json:"answer,omitempty"`
	StateBefore *historyStaleState  `json:"state_before,omitempty"`
	StateAfter  *historyStaleState  `json:"state_after,omitempty"`
	Serial      *historySerial      `json:"serial,omitempty"`
}

type historyCheck struct {
	BlockID         string            `json:"block_id"`
	ComparedWith    []historyBasis    `json:"compared_with"`
	ComparedNothing string            `json:"compared_nothing,omitempty"`
	PassAnswer      string            `json:"pass_answer"`
	PassReason      string            `json:"pass_reason,omitempty"`
	Subjects        []historySubject  `json:"subjects,omitempty"`
	Results         []historyStanding `json:"results,omitempty"`
}

type historyBasis struct {
	Kind        string `json:"kind"`
	Repo        string `json:"repo,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Branch      string `json:"branch,omitempty"`
	MergeCommit string `json:"merge_commit,omitempty"`
	PullRequest *int   `json:"pull_request,omitempty"`
	Merged      bool   `json:"merged,omitempty"`
}

type historySubject struct {
	Basis   historyBasis `json:"basis"`
	Answer  string       `json:"answer"`
	Reason  string       `json:"reason,omitempty"`
	CIState string       `json:"ci_state,omitempty"`
}

type historyStanding struct {
	ID     string        `json:"id"`
	Commit string        `json:"commit"`
	Answer string        `json:"answer"`
	Basis  *historyBasis `json:"basis,omitempty"`
	Reason string        `json:"reason,omitempty"`
	Repo   string        `json:"repo,omitempty"`
}

type historyFill struct {
	Command   string    `json:"command"`
	Placement string    `json:"placement,omitempty"`
	Absent    bool      `json:"absent,omitempty"`
	Why       string    `json:"why,omitempty"`
	Started   time.Time `json:"started,omitzero"`
	Ended     time.Time `json:"ended,omitzero"`
	Exit      *int      `json:"exit,omitempty"`
	LastLine  string    `json:"last_line,omitempty"`
}
