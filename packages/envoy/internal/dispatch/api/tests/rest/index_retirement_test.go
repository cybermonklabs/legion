//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func recordedMessages(recorder *logtest.Recorder, level slog.Level) []string {
	own := []string{platform.IndexesRetiredLineForTest, platform.IndexRetirementHeldLineForTest, platform.IndexRetirementDeferredLineForTest, platform.IndexRetirementFailedLineForTest,
		platform.UpkeepRetiredLineForTest, platform.UpkeepRetirementWaitsLineForTest, platform.UpkeepRetirementDeferredLineForTest, platform.UpkeepRetirementFailedLineForTest}
	var messages []string
	for _, record := range recorder.Records() {
		if record.Level == level && slices.Contains(own, record.Message) {
			messages = append(messages, record.Message)
		}
	}
	return messages
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementLogsEachDeferredOrFailedTryAndTriesAgain(t *testing.T) {
	type try struct {
		dropped []string
		err     error
	}
	type loop func(context.Context, clock.Clock, func(context.Context) ([]string, error), time.Duration, <-chan struct{})
	for _, tc := range []struct {
		name               string
		run                loop
		tries              []try
		info, warn, failed []string
	}{
		{
			name: "the indexes", run: platform.RunIndexRetirementOnForTest,
			tries: []try{
				{err: fmt.Errorf("%w: a lock wait timed out", store.ErrIndexRetirementDeferred)},
				{err: errors.New("the catalog could not be read")},
				{},
			},
			warn: []string{platform.IndexRetirementDeferredLineForTest}, failed: []string{platform.IndexRetirementFailedLineForTest},
		},
		{
			name: "the older search upkeep", run: platform.RunUpkeepRetirementOnForTest,
			tries: []try{
				{err: store.ErrSearchUpkeepNotActivated},
				{err: fmt.Errorf("%w (issue OWED-1 among it)", store.ErrOlderUpkeepOwed)},
				{err: store.ErrIndexRetirementHeld},
				{err: fmt.Errorf("%w: a lock wait timed out", store.ErrIndexRetirementDeferred)},
				{dropped: []string{"public.embeddings_pending"}, err: fmt.Errorf("%w: a lock wait timed out", store.ErrUpkeepRetirementDeferred)},
				{dropped: []string{"public.search_coverage_counts"}},
			},
			info:   []string{platform.UpkeepRetirementWaitsLineForTest, platform.IndexRetirementHeldLineForTest, platform.UpkeepRetiredLineForTest},
			warn:   []string{platform.IndexRetirementDeferredLineForTest, platform.UpkeepRetirementDeferredLineForTest},
			failed: []string{platform.UpkeepRetirementFailedLineForTest},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			tried := 0
			retire := func(context.Context) ([]string, error) {
				answer := tc.tries[tried]
				tried++
				return answer.dropped, answer.err
			}
			fake := clocktest.New(time.Now())
			const retry = time.Minute
			serving := make(chan struct{})
			close(serving)
			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.run(context.Background(), fake, retire, retry, serving)
			}()
			for wait := 1; wait < len(tc.tries); wait++ {
				fake.AwaitArmed(t, fmt.Sprintf("the retirement's wait after its try %d", wait), 1)
				fake.Advance(retry)
			}
			testwait.Receive(t, "the retirement to end at the try that answers", done)
			if tried != len(tc.tries) {
				t.Fatalf("the task tried %d times; want %d", tried, len(tc.tries))
			}
			for level, want := range map[slog.Level][]string{slog.LevelInfo: tc.info, slog.LevelWarn: tc.warn, slog.LevelError: tc.failed} {
				if logged := recordedMessages(records, level); !slices.Equal(logged, want) {
					t.Errorf("the task logged %q at %s; want %q", logged, level, want)
				}
			}
		})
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
