package main

import (
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	resultsHistoryPlanFile   = "results-history-plan.json"
	resultsHistoryFeedFile   = "results-history-feed.json"
	resultsHistoryFillFile   = "results-history-fill.json"
	resultsHistoryWindowFile = "results-history-window.json"
	resultsHistoryAnswersFmt = "results-history-answers-%s.json"
	resultsHistorySchema     = 1
)

// The classes of a seeded head, and of its issue: fed by events, left to the history fill, or
// left out of both.
const (
	historyClassFed     = "fed"
	historyClassFill    = "fill"
	historyClassLeftOut = "left_out"
)

// The labels of the answers captures: before the window's first move, after the window on the
// build under test, and on main's build against the same store and fake.
const (
	historyCaptureBefore = "before"
	historyCaptureHead   = "head"
	historyCaptureMain   = "main"
)

// The read classes a results-history read names in its User-Agent, as
// historyUserAgentPrefix + class + "/" + read id, so the judge finds each read's access line.
const (
	historyUserAgentPrefix = "loadgen-results-history/"
	historyReadComplete    = "complete"
	historyReadStale       = "stale"
	historyReadWithheld    = "withheld"
	historyReadCapture     = "capture"
	historyReadMoved       = "moved"
)

// The kinds of a planned result write.
const (
	historyResultAtHead       = "at_head"
	historyResultHoldsMerge   = "holds_merge"
	historyResultLacksMerge   = "lacks_merge"
	historyResultBeforeMerge  = "before_merge_event"
	historyResultAfterMerge   = "after_merge_event"
	historyResultOffBranch    = "off_branch"
	historyResultStaleNo      = "stale_no"
	historyResultRefusedWrite = "refused_write"
)

// The kinds of a window step.
const (
	historyStepMerge     = "merge"
	historyStepPush      = "push"
	historyStepForced    = "forced_push"
	historyStepLatePush  = "late_push"
	historyStepBasePush  = "base_push"
	historyStepResult    = "result"
	historyStepStaleOpen = "stale_probe"
)

// resultsHistoryPlan is what loadgen results-history-plan writes: the one history the fake is
// told, each seeded head's class, the issues the run writes a Verification document on, reads
// and captures, the events fed before the window, and the window's steps. Everything in it is a
// pure function of the seeded heads and the seed.
type resultsHistoryPlan struct {
	Schema       int                `json:"schema"`
	Seed         uint64             `json:"seed"`
	Heads        []historyHead      `json:"heads"`
	History      githubfake.History `json:"history"`
	Verification string             `json:"verification"`
	Checks       historyChecks      `json:"checks"`
	Issues       []historyIssue     `json:"issues"`
	Watches      []githubfake.Rule  `json:"watches"`
	Prewindow    historyPrewindow   `json:"prewindow"`
	Window       []historyStep      `json:"window"`
	Counts       historyPlanCounts  `json:"counts"`
}

// historyChecks names the Verification checks the plan's document holds: a before_merge check CI
// proves, by its check run's name; a before_merge check results at open heads are written to; and
// an after_merge check results are written to.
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

// historyIssue is one issue the run writes a Verification document on: its class, the
// repository and pull requests of its heads the plan reads it by, whether its document holds the
// CI check (a head of it draws a check run), and the reads it gets: complete, stale, moved (a
// result at a commit a window move puts on a branch) and the answers captures.
type historyIssue struct {
	Key      string `json:"key"`
	Class    string `json:"class"`
	Repo     string `json:"repo"`
	Pulls    []int  `json:"pulls"`
	CI       bool   `json:"ci,omitempty"`
	Complete bool   `json:"complete,omitempty"`
	Stale    bool   `json:"stale,omitempty"`
	Moved    bool   `json:"moved,omitempty"`
	Capture  bool   `json:"capture,omitempty"`
}

// historyEvent is one GitHub webhook delivery the run feeds, before its body: historyEventBody
// builds the body from it and the plan's history at send time. A pull_request event names the
// pull's state at the event (Merged, its MergeCommit) since the history holds its state at the
// end; At is the event's time, the send's time where it is zero.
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
	Refuse  *githubfake.Rule `json:"refuse,omitempty"`
}

// historyPrewindow is what the run feeds before the window: the CI of each whole head (built at
// send time from githubfake.HeadCIOf and the fake's made time), the events of the fed heads in
// order, and, after the history fill, the results written before the window.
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

// historyStep is one step of the window, At (a fraction of the window's duration) after the window
// opens: Rule is armed and the fake told Move before Events are posted in their order, or Result
// is written. Issues names the issues whose moved reads start at the step (on a move) or the
// stale issue (on the stale probe). A Move's Merge takes its time when the step runs.
type historyStep struct {
	At     float64          `json:"at"`
	Kind   string           `json:"kind"`
	Move   *githubfake.Move `json:"move,omitempty"`
	Rule   *githubfake.Rule `json:"rule,omitempty"`
	Events []historyEvent   `json:"events,omitempty"`
	Result *historyResult   `json:"result,omitempty"`
	Issues []string         `json:"issues,omitempty"`
}

// historyPlanCounts are the plan's own counts, which the dry run prints and the judge posts.
// ClosedIssues counts the issues of fed and fill heads the plan writes nothing on, since Dispatch
// takes no new document version on a closed issue.
type historyPlanCounts struct {
	SeededHeads    int            `json:"seeded_heads"`
	WholeHeads     int            `json:"whole_heads"`
	Runs           int            `json:"runs"`
	Events         map[string]int `json:"events"`
	FedHeads       int            `json:"fed_heads"`
	FillHeads      int            `json:"fill_heads"`
	LeftOutHeads   int            `json:"left_out_heads"`
	BranchMoves    int            `json:"branch_moves"`
	LatePushes     int            `json:"late_pushes"`
	Results        map[string]int `json:"results"`
	Issues         int            `json:"issues"`
	ClosedIssues   int            `json:"closed_issues"`
	CompleteIssues int            `json:"complete_issues"`
	MovedIssues    int            `json:"moved_issues"`
	CaptureIssues  int            `json:"capture_issues"`
	Watches        int            `json:"watches"`
	Commits        int            `json:"commits"`
}

// historyFeedRecord is what loadgen results-history-feed writes: what it told the fake, the
// deliveries it posted by event and answer, the Verification documents and results it wrote.
type historyFeedRecord struct {
	Schema        int                    `json:"schema"`
	Started       time.Time              `json:"started"`
	Ended         time.Time              `json:"ended"`
	CIMadeAt      time.Time              `json:"ci_made_at"`
	HistoryTold   int                    `json:"history_told"`
	WatchesArmed  int                    `json:"watches_armed"`
	Deliveries    map[string]historySent `json:"deliveries"`
	Verifications historySent            `json:"verifications"`
	Results       []historyWrite         `json:"results"`
	Settled       time.Duration          `json:"settled"`
}

type historySent struct {
	Sent     int            `json:"sent"`
	Answered map[string]int `json:"answered"`
}

// historyWrite is one result write and its tries: each try's status and, refused, the
// Retry-After it named.
type historyWrite struct {
	Result historyResult `json:"result"`
	Tries  []historyTry  `json:"tries"`
}

type historyTry struct {
	At         time.Time `json:"at"`
	Status     int       `json:"status"`
	Code       string    `json:"code,omitempty"`
	RetryAfter string    `json:"retry_after,omitempty"`
}

// historyWindowRecord is what loadgen results-history-window writes: each step as it ran, each
// result write with its tries, each read with its answer, and, read from the fake at the end, its
// rule counts and the moves it took.
type historyWindowRecord struct {
	Schema  int                              `json:"schema"`
	Started time.Time                        `json:"started"`
	Ended   time.Time                        `json:"ended"`
	Steps   []historyStepRun                 `json:"steps"`
	Results []historyWrite                   `json:"results"`
	Reads   []historyRead                    `json:"reads"`
	Rules   map[string]githubfake.RuleCounts `json:"rules"`
	Moves   []githubfake.MoveRecord          `json:"moves"`
}

// historyStepRun is one window step as it ran: its move (Repo, Branch, Tip), when the listener
// answered its push (PushedAt) and when Dispatch's branch_tips first named the tip (StoredAt).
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

// The two routes a results-history read names.
const (
	historyRouteV1 = "v1"
	historyRouteV2 = "v2"
)

// historyAnswers is one answers capture: for each captured issue and route, the projection of
// the answer that carries its merge-hold, on-branch, commit-message and CI answers.
type historyAnswers struct {
	Schema int                       `json:"schema"`
	Label  string                    `json:"label"`
	Build  string                    `json:"build"`
	At     time.Time                 `json:"at"`
	Issues []historyIssueAnswers     `json:"issues"`
	Reads  []historyRead             `json:"reads"`
	Fake   map[string]map[string]int `json:"fake_requests,omitempty"`
}

type historyIssueAnswers struct {
	Key    string                        `json:"key"`
	Class  string                        `json:"class"`
	Routes map[string]historyRouteAnswer `json:"routes"`
}

type historyRouteAnswer struct {
	Status int            `json:"status"`
	Checks []historyCheck `json:"checks"`
}

// historyRead is one GET of a results route the run made: its id, which its User-Agent names, its
// class and route, its answer projected, what that answer held that was not known; for a capture
// read, the fake's requests by dependency (githubfake.Dependency*) while it was in flight; and, for
// a withheld read, which the window makes one at a time, how many requests each watch rule of its
// issue's left-out heads matched while it was in flight, by rule id.
type historyRead struct {
	ID        int64               `json:"id"`
	Class     string              `json:"class"`
	Route     string              `json:"route"`
	Issue     string              `json:"issue"`
	At        time.Time           `json:"at"`
	Status    int                 `json:"status"`
	ElapsedMS float64             `json:"elapsed_ms"`
	NotKnown  int                 `json:"not_known"`
	Reasons   []string            `json:"reasons,omitempty"`
	Answer    *historyRouteAnswer `json:"answer,omitempty"`
	Fake      map[string]int      `json:"fake,omitempty"`
	Rules     map[string]int      `json:"rules,omitempty"`
}

// historyCheck is one check block of an answer, cut to what the merge-hold, on-branch,
// commit-message and CI answers decide: its bases, why it compared nothing, its pass and each
// subject's, and where each result's commit stands. learned_at and every time are dropped.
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

// historyFill is what the harness around the run writes of the one-time history fill it ran
// before the window (results-history-fill.json): the command, where it was placed (prewindow,
// window:<offset> or off), whether the build has it, its exit and its last line.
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
