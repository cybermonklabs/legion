package runner

import (
	"fmt"
	"io"
	"log/slog"
	"time"
)

// Request asks one architecture's runner to test one push of a staging. Run is the identity the
// bot wrote in its staging record before it called, so a repeat of the call names the same run.
type Request struct {
	Run     string     `json:"run"`
	Repo    string     `json:"repo"`
	Staging string     `json:"staging"`
	Push    int        `json:"push"`
	SHA     string     `json:"sha"`
	Base    string     `json:"base"`
	Ref     string     `json:"ref"`
	Read    ReadAccess `json:"read"`
}

// ReadAccess is how the runner fetches the repository, which it only reads: empty for a public
// repository; for a private one, an installation token and the permissions GitHub answered when
// the bot minted it. It holds a credential, so every form of it a log or an error can print is
// redacted; only its JSON carries it, from the bot to the runner, which writes it to no file.
type ReadAccess struct {
	Token       string            `json:"token,omitempty"`
	Permissions map[string]string `json:"permissions,omitempty"`
}

const redacted = "[redacted]"

// String, GoString, LogValue and Format print the access as [redacted], whatever the verb or the
// logger.
func (ReadAccess) String() string               { return redacted }
func (ReadAccess) GoString() string             { return redacted }
func (ReadAccess) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (a ReadAccess) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }

// Verdict is a run's verdict: Green only when every check the run owed passed and the verdict
// reader judged every requested label PASS and complete; Unavailable where the runner or its
// executor could not judge the push, which the bot answers with the GitHub run.
type Verdict string

// The verdicts of a run.
const (
	Green       Verdict = "green"
	Red         Verdict = "red"
	Unavailable Verdict = "unavailable"
)

// The states of a run: running from its start until its verdict, and finished after.
const (
	StateRunning  = "running"
	StateFinished = "finished"
)

// The reasons of an unavailable run, in Result.Reason. ReasonBazelExit, ReasonBazelNotStarted,
// ReasonNoExecutorStarted and ReasonRunnerSetup start a reason that names more:
// bazel_exit_<n> for an infrastructure exit n of Bazel's, bazel_not_started:<the option or file
// Bazel refused before its build started>, no_executor_started:<a detail of the start signal> and
// runner_setup:<what of the runner's own host failed>. ReasonHistoryStalled is a history step
// (the clone, fetch and checkout before any Bazel command) still running at the detection bound,
// which counts the executor's start from the run's first Bazel command and so never blames the
// executor for the history.
const (
	ReasonRunnerLost                  = "runner_lost"
	ReasonExecutorStopped             = "executor_stopped"
	ReasonRunBound                    = "run_bound"
	ReasonCancelled                   = "cancelled"
	ReasonBEPRemoteFailure            = "bep_remote_failure"
	ReasonBEPRemoteEnvironmentFailure = "bep_remote_environment_failure"
	ReasonBEPOutOfMemory              = "bep_out_of_memory"
	ReasonBazelExit                   = "bazel_exit"
	ReasonBazelNotStarted             = "bazel_not_started"
	ReasonNoExecutorStarted           = "no_executor_started"
	ReasonRunnerSetup                 = "runner_setup"
	ReasonHistoryStalled              = "history_stalled"
)

// The details of the start signal, each after no_executor_started:. ExecutorRefused and
// ExecutorFailed name the property set after a colon: executor_refused:<set>.
const (
	ExecutorStalled     = "executor_stalled"
	ExecutorRefused     = "executor_refused"
	ExecutorFailed      = "executor_failed"
	AuthFailed          = "auth_failed"
	ExecutorUnreachable = "executor_unreachable"
)

// The reasons of a red run beside the ID of the owed check that failed: missing_check:<id> for an
// owed check that left no result, and tests for a test command that did not exit 0.
const (
	ReasonMissingCheck = "missing_check"
	ReasonTests        = "tests"
)

// CheckResult is one owed check of RequiredChecks and its outcome on the runner's architecture.
type CheckResult struct {
	ID      string  `json:"id"`
	Outcome Outcome `json:"outcome"`
	Detail  string  `json:"detail,omitempty"`
}

// TargetResult is one test target's result on one architecture.
type TargetResult struct {
	Label  string `json:"label"`
	Arch   string `json:"arch"`
	Status string `json:"status"`
	// Key is the route's complete input key of the target's test action. The GitHub legs keep no
	// execution log in their artifacts, so a native result's Key is empty, and a key is compared
	// only with a key of its own route.
	Key string `json:"key"`
	// KeyRun is the run whose compact execution log holds Key, set only where the key came from an
	// earlier run.
	KeyRun string `json:"key_run,omitempty"`
	Cached bool   `json:"cached"`
}

// Outputs names each Bazel command of a run, by which a reader finds the command's results.
type Outputs struct {
	Invocations []Invocation `json:"invocations"`
}

// Invocation is one Bazel command of a run: ID is its build events' started.uuid, Command its
// Bazel command, and URL its --bes_results_url followed by ID.
type Invocation struct {
	ID      string `json:"id"`
	Command string `json:"command"`
	URL     string `json:"url"`
}

// Result is a run as the runner holds it. ExitCodes holds each Bazel command's exit status by
// "<arch>/<check>", the test command's under "<arch>/tests"; ServerRestarted says, by
// architecture, that the run found no Bazel server of the run before it, or left another.
type Result struct {
	Run             string          `json:"run"`
	Repo            string          `json:"repo"`
	SHA             string          `json:"sha"`
	State           string          `json:"state"`
	Verdict         Verdict         `json:"verdict,omitempty"`
	Reason          string          `json:"reason,omitempty"`
	ExitCodes       map[string]int  `json:"exit_codes"`
	RequestedAt     time.Time       `json:"requested_at"`
	StartedAt       time.Time       `json:"started_at,omitzero"`
	EndedAt         time.Time       `json:"ended_at,omitzero"`
	ServerRestarted map[string]bool `json:"server_restarted"`
	Checks          []CheckResult   `json:"checks"`
	Targets         []TargetResult  `json:"targets"`
	Outputs         Outputs         `json:"outputs"`
}

// Health is what a runner tells the bot of itself: its architecture, the tags it leaves out of
// every run, and the start signal of each property set it serves.
type Health struct {
	Arch        string            `json:"arch"`
	ExcludeTags []string          `json:"exclude_tags"`
	Probes      map[string]string `json:"probes"`
}

// The codes of the API's refusals, in the error field of their JSON body.
const (
	CodeBadRequest  = "bad_request"
	CodeInFlight    = "run_in_flight"
	CodeRunConflict = "run_conflict"
	CodeUnknownRun  = "unknown_run"
	CodeStopping    = "runner_stopping"
	// CodeWriteGrant refuses a request whose read access is not shown read-only: a token with no
	// permissions, a permission that is not read, or a field the wire does not have.
	CodeWriteGrant = "write_grant"
	// CodeUnauthorized refuses a caller with no token of an account the runner admits.
	CodeUnauthorized = "unauthorized"
	// CodeIdentityUnchecked is a 503 with Retry-After: the runner could not read its issuer to
	// check the caller's token, so it did nothing and the same call made again is no repeat.
	CodeIdentityUnchecked = "identity_unchecked"
)

// APIError is a refusal of the runner's API: its status and the code of its body.
type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"error"`
	Message string `json:"message,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("merge bot runner: %d %s: %s", e.Status, e.Code, e.Message)
}
