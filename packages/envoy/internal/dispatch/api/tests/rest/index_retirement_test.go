//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func recordedMessages(recorder *logtest.Recorder, level slog.Level) []string {
	own := []string{platform.IndexesRetiredLineForTest, platform.IndexRetirementHeldLineForTest, platform.IndexRetirementDeferredLineForTest, platform.IndexRetirementFailedLineForTest}
	var messages []string
	for _, record := range recorder.Records() {
		if record.Level == level && slices.Contains(own, record.Message) {
			messages = append(messages, record.Message)
		}
	}
	return messages
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementTriesNothingUntilTheProcessServes(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	testwait.Bubble(t, func(t testing.TB) {
		serving, done := make(chan struct{}), make(chan struct{})
		tries := 0
		retire := func(context.Context) ([]string, error) {
			tries++
			return nil, nil
		}
		go func() {
			defer close(done)
			platform.RunIndexRetirementOnForTest(context.Background(), clock.Real(), retire, time.Minute, serving)
		}()
		testwait.Idle(t, 24*time.Hour, "the task's own retry is a minute, so a timer of its that could start it before the process serves fires within the day")
		if logged := len(records.Records()); tries != 0 || logged != 0 {
			t.Fatalf("in the day before the process served the task tried %d times and logged %d lines, want no try at all", tries, logged)
		}
		close(serving)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("the task still runs after the process served, want it ended by its first try")
		}
		if tries != 1 {
			t.Errorf("the task tried %d times once the process served, want once", tries)
		}
	})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementLogsEachDeferredOrFailedTryAndTriesAgain(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	answers := []error{
		fmt.Errorf("%w: a lock wait timed out", store.ErrIndexRetirementDeferred),
		errors.New("the catalog could not be read"),
		nil,
	}
	tries := 0
	retire := func(context.Context) ([]string, error) {
		err := answers[tries]
		tries++
		return nil, err
	}
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	done := make(chan struct{})
	go func() {
		defer close(done)
		platform.RunIndexRetirementOnForTest(context.Background(), fake, retire, retry, serving)
	}()
	for try := 1; try < len(answers); try++ {
		fake.AwaitArmed(t, fmt.Sprintf("the retirement's wait after its try %d", try), 1)
		fake.Advance(retry)
	}
	testwait.Receive(t, "the retirement to end at the try that answers", done)
	if tries != len(answers) {
		t.Fatalf("the task tried %d times; want %d", tries, len(answers))
	}
	if warned := recordedMessages(records, slog.LevelWarn); !slices.Equal(warned, []string{platform.IndexRetirementDeferredLineForTest}) {
		t.Fatalf("the task warned %q; want [%q]", warned, platform.IndexRetirementDeferredLineForTest)
	}
	if failed := recordedMessages(records, slog.LevelError); !slices.Equal(failed, []string{platform.IndexRetirementFailedLineForTest}) {
		t.Fatalf("the task logged errors %q; want [%q]", failed, platform.IndexRetirementFailedLineForTest)
	}
	if info := recordedMessages(records, slog.LevelInfo); len(info) != 0 {
		t.Fatalf("the task logged %q at INFO; want nothing, since no try dropped an index", info)
	}
}

// A try that waits for a session holding another index build's key logs at INFO: that build can take
// hours, and the wait ends with it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementLogsItsWaitForAnotherBuildAtInfo(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	tries := 0
	retire := func(context.Context) ([]string, error) {
		tries++
		if tries == 1 {
			return nil, fmt.Errorf("%w: a session holds its key", store.ErrIndexRetirementBehindBuild)
		}
		return nil, nil
	}
	fake := clocktest.New(time.Now())
	serving := make(chan struct{})
	close(serving)
	done := make(chan struct{})
	go func() {
		defer close(done)
		platform.RunIndexRetirementOnForTest(context.Background(), fake, retire, time.Minute, serving)
	}()
	fake.AwaitArmed(t, "the retirement's wait after its first try", 1)
	fake.Advance(time.Minute)
	testwait.Receive(t, "the retirement to end at its second try", done)
	if info := recordedMessages(records, slog.LevelInfo); !slices.Equal(info, []string{platform.IndexRetirementDeferredLineForTest}) {
		t.Errorf("the task logged %q at INFO; want [%q]", info, platform.IndexRetirementDeferredLineForTest)
	}
	if warned := recordedMessages(records, slog.LevelWarn); len(warned) != 0 {
		t.Errorf("the task warned %q; want nothing", warned)
	}
}
