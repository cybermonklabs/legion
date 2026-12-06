// Command pr-title-repair re-runs a pull request head's newest failed or cancelled pr-title.yaml
// run once a title or body edit newer than its attempt exists, and refuses every other case
// (package prtitle).
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/ci/internal/prtitle"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(status)
}

// usageError is a command line the helper refuses before it reads the environment or calls GitHub.
type usageError struct{ error }

// exitStatus ends a command that wrote its document with a status other than 0.
type exitStatus int

func (s exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(s)) }

func execute(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	root := newRoot(stdout, stderr, getenv)
	root.SetArgs(args)
	err := root.ExecuteContext(ctx)
	var usage usageError
	var status exitStatus
	switch {
	case err == nil:
		return 0
	case errors.As(err, &usage):
		fmt.Fprintf(stderr, "pr-title-repair: %v\n", err)
		return 2
	case errors.As(err, &status):
		return int(status)
	default:
		fmt.Fprintf(stderr, "pr-title-repair: %v\n", err)
		return 1
	}
}

func usageArgs(check cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := check(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

const rootHelp = `pr-title-repair re-runs a pull request head's newest failed or cancelled
.github/workflows/pr-title.yaml run once a title or body edit newer than that run's attempt
exists. check-pr-text.sh reads the title and body from GitHub when it runs, so the native re-run
judges the text as it stands and clears the old row. A failure is re-run only where its attempt
and job both started in an earlier second than the newest title or body edit.

Before a re-run each mode verifies that the pull request is open at the head named; that the run
is this repository's pr-title.yaml pull_request run; that it bears the head's newest pr-title row
and its newest attempt failed (timed_out included) or was cancelled (a running attempt is
deferred); and that the edit came in a later second than both the attempt's run_started_at and
its job's start. Only the cutover re-runs a cancelled row once with no newer edit.

Each mode writes one JSON document, to standard output or --out, and makes no write without
--apply. With GITHUB_TOKEN set it calls GitHub with that token through the standard HTTP client
and the proxy the environment names; without it, through ` + "`gh api`" + ` under the caller's own
authentication. It prints no header and no credential.

Exit status: 0 once edit wrote its outcome, whatever the result; 0 once completion wrote its
outcome, 1 when its result is error or budget; 0 once cutover wrote a complete document, 1 when
it is incomplete (a read refused, the budget's floor, or a pr-title.yaml attempt from before the
merge still running); 1 when no document could be written; 2 for a command line it refuses. An
error or budget outcome of edit or completion also prints a ::warning workflow command to
standard error, which a workflow run shows as an annotation on the helper's step.`

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// common holds the flags every mode takes.
type common struct {
	repo, out string
}

func (c *common) bind(cmd *cobra.Command) {
	cmd.Flags().StringVar(&c.repo, "repo", "", "the repository, as owner/name (required)")
	cmd.Flags().StringVar(&c.out, "out", "", "write the JSON document to this file rather than standard output")
}

func (c *common) check() error {
	if !repoPattern.MatchString(c.repo) {
		return usageError{fmt.Errorf("--repo %q is not owner/name", c.repo)}
	}
	return nil
}

func keepCalls(cmd *cobra.Command, value int) (int, error) {
	if !cmd.Flags().Changed("keep-calls") {
		return -1, nil
	}
	if value < 0 {
		return 0, usageError{fmt.Errorf("--keep-calls %d is below 0", value)}
	}
	return value, nil
}

func parseTime(flag, value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, usageError{fmt.Errorf("--%s %q is not an RFC 3339 time", flag, value)}
	}
	return parsed, nil
}

func newRoot(stdout, stderr io.Writer, getenv func(string) string) *cobra.Command {
	group := func(name, short string, children ...*cobra.Command) *cobra.Command {
		cmd := &cobra.Command{Use: name, Short: short, Args: usageArgs(cobra.NoArgs),
			RunE: func(*cobra.Command, []string) error { return usageError{errors.New(name + " needs a subcommand")} }}
		cmd.AddCommand(children...)
		return cmd
	}
	root := group("pr-title-repair", "Re-run a head's old failed or cancelled pr-title.yaml row after a newer text edit")
	root.Long = rootHelp
	root.SilenceUsage, root.SilenceErrors = true, true
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })

	write := func(c *common, document any) error {
		data, err := json.MarshalIndent(document, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if c.out == "" {
			_, err = stdout.Write(data)
			return err
		}
		return os.WriteFile(c.out, data, 0o644)
	}
	// finish ends edit and completion repair: the outcome's summary line and its annotation, if
	// any, on standard error, then its document, then the exit status annotate gives it.
	finish := func(c *common, out prtitle.Outcome) error {
		fmt.Fprintf(stderr, "pr-title-repair: %s: #%d at %s: %s: %s\n", out.Mode, out.PullRequest, out.Head, out.Result, out.Reason)
		annotation, status := annotate(out)
		if annotation != "" {
			fmt.Fprintln(stderr, annotation)
		}
		if err := write(c, out); err != nil {
			return err
		}
		if status != 0 {
			return exitStatus(status)
		}
		return nil
	}

	root.AddCommand(
		group("edit", "Repair after an edit of a pull request's title or body", newEditRepair(getenv, finish)),
		group("completion", "Repair after a pr-title.yaml run completed", newCompletionRepair(getenv, finish)),
		group("cutover", "The merge-time cutover over every open pull request", newCutoverRun(getenv, write, stderr)),
	)
	return root
}

// workflowData escapes a workflow command's message as GitHub's runner requires.
var workflowData = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")

// annotate is what an edit or completion outcome adds to its summary line. An error or budget
// result also prints a ::warning workflow command, which a workflow run shows as an annotation on
// the helper's step, and completion, which posts no required check, then exits 1 so that its run
// fails. Edit exits 0: its job reports the required pr-title, and private-names-sweep.sh reads the
// document only on exit 0. Every other result has no annotation and exit status 0.
func annotate(out prtitle.Outcome) (annotation string, status int) {
	if out.Result != prtitle.Error && out.Result != prtitle.Budget {
		return "", 0
	}
	subject := out.Mode
	if out.PullRequest != 0 {
		subject += fmt.Sprintf(" #%d", out.PullRequest)
	}
	if out.Head != "" {
		subject += " at " + out.Head
	}
	if run := cmp.Or(out.Run, out.TriggerRun); run != 0 {
		subject += fmt.Sprintf(", run %d", run)
	}
	if out.Mode == "completion" {
		status = 1
	}
	message := fmt.Sprintf("%s: %s: %s", subject, out.Result, out.Reason)
	return "::warning title=pr-title-repair::" + workflowData.Replace(message), status
}

type writer func(*common, any) error

func newEditRepair(getenv func(string) string, finish func(*common, prtitle.Outcome) error) *cobra.Command {
	var c common
	var pull, keep int
	var head, editedAt string
	var apply bool
	cmd := &cobra.Command{Use: "repair", Short: "Repair the head's newest pr-title.yaml row after an edit of its title or body",
		Long: "Repair the head's newest pr-title.yaml row after an edit of the pull request's title or body.\n" +
			"Without --edited-at the edit is the newest of the body's edits and the title's renames,\n" +
			"read live; a change of the base is no text edit.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.check(); err != nil {
				return err
			}
			if pull <= 0 {
				return usageError{fmt.Errorf("--pull-request %d is not a pull request number", pull)}
			}
			if !prtitle.IsSHA(head) {
				return usageError{fmt.Errorf("--head %q is not a commit's 40 hexadecimal digits", head)}
			}
			request := prtitle.EditRequest{PullRequest: pull, Head: head}
			if cmd.Flags().Changed("edited-at") {
				at, err := parseTime("edited-at", editedAt)
				if err != nil {
					return err
				}
				request.EditedAt = &at
			}
			floor, err := keepCalls(cmd, keep)
			if err != nil {
				return err
			}
			repairer := &prtitle.Repairer{Client: prtitle.DefaultClient(getenv("GITHUB_TOKEN"), floor), Repository: c.repo, Apply: apply}
			return finish(&c, repairer.Edit(cmd.Context(), request))
		}}
	c.bind(cmd)
	cmd.Flags().IntVar(&pull, "pull-request", 0, "the pull request's number (required)")
	cmd.Flags().StringVar(&head, "head", "", "the head commit the edit's event named (required)")
	cmd.Flags().StringVar(&editedAt, "edited-at", "", "the edit's time, RFC 3339; without it, the newest text edit read live")
	cmd.Flags().IntVar(&keep, "keep-calls", 0, "send no REST request once GitHub's last answer left this many calls or fewer")
	cmd.Flags().BoolVar(&apply, "apply", false, "request the re-run; without it, report what would be done")
	return cmd
}

func newCompletionRepair(getenv func(string) string, finish func(*common, prtitle.Outcome) error) *cobra.Command {
	var c common
	var run int64
	var apply bool
	cmd := &cobra.Command{Use: "repair", Short: "Repair after a pr-title.yaml run completed, taking its pull request and head from the run",
		Long: "Read a completed pr-title.yaml run through the Actions API, take its pull request and head from it\n" +
			"(refusing no open pull request at its branch, or more than one), and repair as edit repair does\n" +
			"with the newest text edit read live.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.check(); err != nil {
				return err
			}
			if run <= 0 {
				return usageError{fmt.Errorf("--run %d is not a run id", run)}
			}
			repairer := &prtitle.Repairer{Client: prtitle.DefaultClient(getenv("GITHUB_TOKEN"), -1), Repository: c.repo, Apply: apply}
			return finish(&c, repairer.Completion(cmd.Context(), run))
		}}
	c.bind(cmd)
	cmd.Flags().Int64Var(&run, "run", 0, "the completed run's id (required)")
	cmd.Flags().BoolVar(&apply, "apply", false, "request the re-run; without it, report what would be done")
	return cmd
}

func newCutoverRun(getenv func(string) string, write writer, stderr io.Writer) *cobra.Command {
	var c common
	var mergedAt, inventoryPath string
	var keep int
	var apply bool
	cmd := &cobra.Command{Use: "run", Short: "Freeze the cutover's inventory, or apply a frozen one",
		Long: "With --merged-at, list every open pull request whatever its base and freeze the selection into\n" +
			"--out, re-running nothing; take it once every pr-title.yaml run that started before the merge\n" +
			"has completed. With --inventory, apply only that frozen list (--apply), writing each tuple's\n" +
			"outcome to --out; a tuple whose attempt already advanced is already handled, so an apply run\n" +
			"again makes no second request. A cancelled newest row is re-run once with no newer edit; a\n" +
			"failed one needs a newer text edit.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.check(); err != nil {
				return err
			}
			if c.out == "" {
				return usageError{errors.New("--out is required")}
			}
			if (mergedAt == "") == (inventoryPath == "") {
				return usageError{errors.New("give exactly one of --merged-at (take an inventory) and --inventory (apply one)")}
			}
			if mergedAt != "" && apply {
				return usageError{errors.New("--apply applies an --inventory; taking one with --merged-at re-runs nothing")}
			}
			floor, err := keepCalls(cmd, keep)
			if err != nil {
				return err
			}
			repairer := &prtitle.Repairer{Client: prtitle.DefaultClient(getenv("GITHUB_TOKEN"), floor), Repository: c.repo, Apply: apply}
			var outcomes []prtitle.Outcome
			var complete bool
			var incomplete []string
			var document any
			if mergedAt != "" {
				merged, err := parseTime("merged-at", mergedAt)
				if err != nil {
					return err
				}
				taken := repairer.Inventory(cmd.Context(), merged)
				outcomes, complete, incomplete, document = taken.Outcomes, taken.Complete, taken.Incomplete, taken
			} else {
				file, err := os.Open(inventoryPath)
				if err != nil {
					return usageError{err}
				}
				inventory, err := prtitle.ReadInventory(file)
				file.Close()
				if err != nil {
					return usageError{fmt.Errorf("%s: %w", inventoryPath, err)}
				}
				applied, err := repairer.ApplyInventory(cmd.Context(), inventory)
				if err != nil {
					return usageError{fmt.Errorf("%s: %w", inventoryPath, err)}
				}
				outcomes, complete, incomplete, document = applied.Outcomes, applied.Complete, applied.Incomplete, applied
			}
			for _, why := range incomplete {
				fmt.Fprintf(stderr, "pr-title-repair: incomplete: %s\n", why)
			}
			if err := write(&c, document); err != nil {
				return err
			}
			counts := map[prtitle.Result]int{}
			for _, out := range outcomes {
				counts[out.Result]++
			}
			parts := make([]string, 0, len(counts))
			for result, n := range counts {
				parts = append(parts, fmt.Sprintf("%s %d", result, n))
			}
			slices.Sort(parts)
			fmt.Fprintf(stderr, "pr-title-repair: cutover: %d outcome(s) (%s) in %s\n", len(outcomes), strings.Join(parts, ", "), c.out)
			if !complete {
				return exitStatus(1)
			}
			return nil
		}}
	c.bind(cmd)
	cmd.Flags().StringVar(&mergedAt, "merged-at", "", "the merge's time, RFC 3339: take the inventory")
	cmd.Flags().StringVar(&inventoryPath, "inventory", "", "an inventory a --merged-at run wrote: apply it")
	cmd.Flags().IntVar(&keep, "keep-calls", 0, "send no REST request once GitHub's last answer left this many calls or fewer")
	cmd.Flags().BoolVar(&apply, "apply", false, "request the re-runs of the inventory; without it, report what would be done")
	return cmd
}
