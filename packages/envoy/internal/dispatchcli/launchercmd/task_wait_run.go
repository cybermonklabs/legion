package launchercmd

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchlauncher"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

type waitInput struct {
	WaitingOn string    `json:"waiting_on"`
	WakeAt    time.Time `json:"wake_at"`
	OwnJob    *bool     `json:"own_job"`
}

func runTaskWait(cmd *cobra.Command, frame dispatchcli.Frame, out *clikit.Output) error {
	dry, _ := cmd.Flags().GetBool("dry-run")
	if dry {
		return printDryRun(cmd)
	}
	input, err := parseWait(cmd, frame)
	if err != nil {
		return err
	}
	opts, err := writeOptions(cmd, frame, waitRoute)
	if err != nil {
		return err
	}
	result, err := dispatchlauncher.Wait(cmd.Context(), opts, input.WaitingOn, input.WakeAt, *input.OwnJob)
	return emitSaved(cmd, out, result, err)
}

func parseWait(cmd *cobra.Command, frame dispatchcli.Frame) (waitInput, error) {
	var input waitInput
	flags := cmd.Flags()
	own, other := flags.Changed("own-job"), flags.Changed("no-own-job")
	if flags.Changed("body") || flags.Changed("body-file") {
		if flags.Changed("waiting-on") || flags.Changed("wake-at") || own || other {
			return input, clikit.Usage("Use either a body or the individual wait flags.")
		}
		data, err := readBody(cmd, frame)
		if err != nil {
			return input, err
		}
		if err := json.Unmarshal(data, &input); err != nil {
			return input, clikit.Usage("A wait body needs waiting_on, wake_at and own_job.")
		}
	} else {
		if own == other {
			return input, clikit.Usage("Give one of --own-job and --no-own-job.")
		}
		where, _ := flags.GetString("waiting-on")
		when, _ := flags.GetString("wake-at")
		wakeAt, err := time.Parse(time.RFC3339, when)
		if err != nil {
			return input, clikit.Usage("Give --wake-at as an RFC 3339 date and time.")
		}
		ownJob, _ := flags.GetBool("own-job")
		input = waitInput{WaitingOn: where, WakeAt: wakeAt, OwnJob: &ownJob}
	}
	if strings.TrimSpace(input.WaitingOn) == "" || input.WakeAt.IsZero() || input.OwnJob == nil {
		return input, clikit.Usage("A wait needs a nonempty waiting_on, a wake_at date and time, and an own_job boolean.")
	}
	return input, nil
}
