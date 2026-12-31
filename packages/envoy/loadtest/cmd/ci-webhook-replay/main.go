// Command ci-webhook-replay drives the CI webhook rig (loadtest/cievents/README.md): replay sends
// signed GitHub deliveries to a listener at a rates file's per-kind rates, observe records the CI
// copies the listener stores on ENVOY_CI_COPIES, verify checks each sent CI delivery against
// those copies and Dispatch's record, answers publishes the answers of recovery passes and records
// when Dispatch and the listener took them, keeper checks the notification retention consumer's
// coverage, window writes the merge window's repositories, checks and open pull requests for the
// heads that replay sends and says which heads each phase sends, heads counts the sent heads that got
// only a job, relay passes a server's connections on and adds a time to each round trip, trip
// measures a round trip to the database and through the relay, readings compares the receipts stored
// with the deliveries sent and shows the NATS servers' memory, and report reduces the run's samples
// into its report and verdicts, exiting 0 where every verdict passes, 1 where one fails and 2 where
// the samples cannot judge the run (UNKNOWN).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "report" {
		os.Exit(report(os.Args[2:], os.Stdout))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(exitCode(err))
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ci-webhook-replay replay|observe|verify|answers|keeper|window|heads|relay|trip|readings|report [flags]")
	}
	switch args[0] {
	case "replay":
		return replay(ctx, args[1:])
	case "observe":
		return observe(ctx, args[1:])
	case "verify":
		return verifyCmd(ctx, args[1:])
	case "answers":
		return answers(ctx, args[1:])
	case "keeper":
		return keeper(args[1:], os.Stdout)
	case "window":
		return window(args[1:])
	case "heads":
		return countJobsOnlyHeads(args[1:], os.Stdout)
	case "relay":
		return relay(ctx, args[1:], os.Stdout)
	case "trip":
		return trip(ctx, args[1:])
	case "readings":
		return readings(ctx, args[1:], os.Stdout)
	}
	return fmt.Errorf("unknown command %q: want replay, observe, verify, answers, keeper, window, heads, relay, trip, readings or report", args[0])
}
