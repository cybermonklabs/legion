package runnerserver

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// bazelOutcome is what one Bazel command's exit and build events say of it.
type bazelOutcome struct {
	Exit int
	// Started says the command's build events record a started build.
	Started bool
	// Remote is the reason a remote or out-of-memory failure in the build events gives:
	// bep_remote_failure, bep_remote_environment_failure or bep_out_of_memory; "" for none.
	Remote string
	// Refused names the option or file Bazel refused before its build started; "" for a command
	// that started.
	Refused string
}

// verdictInput is what a verdict reads: the architectures it judges and the run's evidence on
// them, each Bazel command's outcome by "<arch>/<step>", the run's time against its bound, and the
// reason the runner could not judge the run, where it could not.
type verdictInput struct {
	Arches      []string
	Evidence    runner.RunnerEvidence
	Commands    map[string]bazelOutcome
	Elapsed     time.Duration
	Bound       time.Duration
	Unavailable string
}

// bazelInfraExits are the exit statuses with which Bazel says its environment or the remote
// service failed, not the code: 32, a remote environment fault; 33, out of memory; 34, a remote
// execution or cache fault; 36, a local environment fault; 37, an internal fault or a crash; 38 and
// 45, a transient and a persistent failure to upload the build events, which Bazel reports in place
// of a failed test's 3 (https://github.com/bazelbuild/bazel/issues/25756); 39, a blob the remote
// cache evicted during the build.
var bazelInfraExits = []int{32, 33, 34, 36, 37, 38, 39, 45}

// remoteFailures are the reasons of a remote or out-of-memory failure in the build events, by a
// test result's status or an abort's reason.
var remoteFailures = map[string]string{
	"REMOTE_FAILURE":             runner.ReasonBEPRemoteFailure,
	"REMOTE_ENVIRONMENT_FAILURE": runner.ReasonBEPRemoteEnvironmentFailure,
	"OUT_OF_MEMORY":              runner.ReasonBEPOutOfMemory,
}

// bazelCommandLineError is Bazel's exit for an error of its command line, an option it refused
// among them.
const bazelCommandLineError = 2

// readBazelOutcome reads one Bazel command's outcome: its exit, the build events at bepPath, of
// which a missing file records no started build, and, for a command whose build never started, the
// option or file its standard error names. A command line Bazel refused, an option or an undefined
// --config with exit 2, never started its build, whatever its build events hold: Bazel writes the
// started event before it expands a --config, and refuses an option of a config's line after.
func readBazelOutcome(exit int, bepPath, stderr string) bazelOutcome {
	lines := stderrLines(stderr)
	if refused := refusedOptionIn(lines); exit == bazelCommandLineError && refused != "" {
		return bazelOutcome{Exit: exit, Refused: refused}
	}
	out := bazelOutcome{Exit: exit}
	if f, err := os.Open(bepPath); err == nil {
		out.Started, out.Remote = readStartAndRemote(f)
		_ = f.Close()
	}
	if !out.Started {
		out.Refused = refusedBy(exit, lines)
	}
	return out
}

// readStartAndRemote reads a command's build events: whether one records a started build, and the
// reason of the first remote or out-of-memory failure among them.
func readStartAndRemote(r io.Reader) (started bool, remote string) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		var event struct {
			ID struct {
				Started json.RawMessage `json:"started"`
			} `json:"id"`
			TestResult struct {
				Status string `json:"status"`
			} `json:"testResult"`
			Aborted struct {
				Reason string `json:"reason"`
			} `json:"aborted"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		started = started || event.ID.Started != nil
		if remote == "" {
			remote = cmp.Or(remoteFailures[event.TestResult.Status], remoteFailures[event.Aborted.Reason])
		}
	}
	return started, remote
}

var (
	// refusedOption is Bazel's refusal of an option of its command line or of an rc file.
	refusedOption = regexp.MustCompile(`^ERROR: (\S+) :: `)
	// undefinedConfig is Bazel's refusal of a --config that no rc file defines.
	undefinedConfig = regexp.MustCompile(`Config value '([^']*)' is not defined in any \.rc file`)
	// bazelDownload is Bazelisk's line before it downloads the Bazel a tree pins, and
	// bazelNotDownloaded its failure, which need not name the URL.
	bazelDownload      = regexp.MustCompile(`Downloading (\S+)\.\.\.$`)
	bazelNotDownloaded = regexp.MustCompile(`could not download Bazel`)
)

// stderrLines are the lines of a command's standard error that hold more than space.
func stderrLines(stderr string) []string {
	var lines []string
	for line := range strings.Lines(stderr) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// refusedOptionIn names the option that Bazel's standard error, by its lines, says it refused: an
// option of its command line or of an rc file, or the config no rc file defines; "" for none.
func refusedOptionIn(lines []string) string {
	for _, line := range lines {
		if m := refusedOption.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	for _, line := range lines {
		if m := undefinedConfig.FindStringSubmatch(line); m != nil {
			return "--config=" + m[1]
		}
	}
	return ""
}

// refusedBy names what Bazel refused before a command's build started, by its standard error's
// lines: the option it refused, the config no rc file defines, the URL of the Bazel that Bazelisk
// could not download, or else its last line; with no standard error, its exit.
func refusedBy(exit int, lines []string) string {
	if refused := refusedOptionIn(lines); refused != "" {
		return refused
	}
	if slices.ContainsFunc(lines, bazelNotDownloaded.MatchString) {
		for _, line := range slices.Backward(lines) {
			if m := bazelDownload.FindStringSubmatch(line); m != nil {
				return m[1]
			}
		}
	}
	if len(lines) == 0 {
		return fmt.Sprintf("exit %d", exit)
	}
	return strings.TrimPrefix(lines[len(lines)-1], "ERROR: ")
}

// verdictOf is a run's verdict and its reason. Unavailable comes first, since a run the runner or
// the service could not finish judges nothing, and a failure such a fault caused is no failure of
// the code: a reason of the runner's own, the run past its bound, a Bazel command whose build never
// started, a remote or out-of-memory failure in the build events, or an exit of Bazel's own fault.
// Then red, naming the first owed check of the table's order that failed (`<id>`) or left no result
// (`missing_check:<id>`), each judged by its row, then the run's test command that did not exit 0
// (`tests`). Green only where every owed check passed and every test command exited 0.
func verdictOf(in verdictInput) (runner.Verdict, string) {
	if in.Unavailable != "" {
		return runner.Unavailable, in.Unavailable
	}
	if in.Elapsed > in.Bound {
		return runner.Unavailable, runner.ReasonRunBound
	}
	commands := slices.Sorted(maps.Keys(in.Commands))
	for _, key := range commands {
		if command := in.Commands[key]; !command.Started {
			return runner.Unavailable, runner.ReasonBazelNotStarted + ":" + command.Refused
		}
	}
	for _, key := range commands {
		if remote := in.Commands[key].Remote; remote != "" {
			return runner.Unavailable, remote
		}
	}
	for _, key := range commands {
		if exit := in.Commands[key].Exit; slices.Contains(bazelInfraExits, exit) {
			return runner.Unavailable, fmt.Sprintf("%s_%d", runner.ReasonBazelExit, exit)
		}
	}
	evidence := evidenceOn(in.Evidence, in.Arches)
	for _, check := range owedChecks() {
		if !check.FailsGroup || check.ID == "judge" {
			continue
		}
		switch check.Runner(evidence) {
		case runner.Failed:
			return runner.Red, check.ID
		case runner.Missing:
			return runner.Red, runner.ReasonMissingCheck + ":" + check.ID
		}
	}
	for _, arch := range in.Arches {
		if command, ok := in.Commands[arch+"/tests"]; ok && command.Exit != 0 {
			return runner.Red, runner.ReasonTests
		}
	}
	return runner.Green, ""
}

// owedChecks is each check ID the runner owes, once, in the table's order, with the entry that
// says what the runner owes for it.
func owedChecks() []runner.Check {
	var out []runner.Check
	for _, check := range runner.RequiredChecks {
		if check.Runner != nil && !slices.ContainsFunc(out, func(c runner.Check) bool { return c.ID == check.ID }) {
			out = append(out, check)
		}
	}
	return out
}

// evidenceOn is the evidence of the architectures named: the selection's classes of those
// architectures, and their targets.
func evidenceOn(r runner.RunnerEvidence, arches []string) runner.RunnerEvidence {
	out := r
	out.Selection = selectionOn(r.Selection, arches)
	out.Targets = nil
	for _, t := range r.Targets {
		if slices.Contains(arches, t.Arch) {
			out.Targets = append(out.Targets, t)
		}
	}
	return out
}

// selectionOn is the selection of the classes of the architectures named.
func selectionOn(s runner.Selection, arches []string) runner.Selection {
	out := s
	out.Legs = map[string]map[string]runner.SelectedLeg{}
	for job, legs := range s.Legs {
		if slices.Contains(arches, runner.ArchOf(job)) {
			out.Legs[job] = legs
		}
	}
	return out
}
