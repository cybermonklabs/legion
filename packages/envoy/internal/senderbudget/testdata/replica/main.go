// Command replica is the catch-up replica that senderbudget's tests start in a process of its own
// (budgetRig.startProcess): it serves the endpoints on the settings of its environment and on the
// clock in the file its one argument names, prints a line once it serves them, and stops once its
// standard input ends. It imports no test helper of the module: catchuptest links testcontainers
// through testnats, whose package init reads every process on the machine at each start of a
// binary that links it, which would add seconds to each start of the replica.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "replica: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 2 {
		return fmt.Errorf("usage: %s <clock file>", os.Args[0])
	}
	file := os.Args[1]
	values, err := catchup.ReadSettings(os.Environ())
	if err != nil {
		return fmt.Errorf("the settings: %w", err)
	}
	now := func() time.Time {
		raw, err := os.ReadFile(file)
		if err != nil {
			panic(fmt.Sprintf("read the clock's file: %v", err))
		}
		at, err := time.Parse(time.RFC3339Nano, string(raw))
		if err != nil {
			panic(fmt.Sprintf("the clock's file holds %q: %v", raw, err))
		}
		return at
	}
	service, err := catchup.New(catchup.Config{Settings: values, ProfileHistory: createdNative{}, Now: now})
	if err != nil {
		return fmt.Errorf("make the replica: %w", err)
	}
	if err := service.Start(context.Background()); err != nil {
		return fmt.Errorf("start the replica: %w", err)
	}
	fmt.Println("the replica process serves its endpoints")
	_, _ = io.Copy(io.Discard, os.Stdin)
	stop, cancel := context.WithTimeout(context.Background(), values.DrainLimit)
	defer cancel()
	if err := service.Stop(stop); err != nil {
		return fmt.Errorf("stop the replica: %w", err)
	}
	return nil
}

// createdNative answers every session as one created native, as catchuptest.Histories answers a
// session no test set: a reservation reads its sender's verified history.
type createdNative struct{}

func (createdNative) ReadProfile(context.Context, string) (catchup.ProfileReading, error) {
	return catchup.ProfileReading{Head: "verified-head-of-the-replica-process", Baseline: catchup.Profile{Name: catchup.ProfileNative, Version: "1"}}, nil
}
