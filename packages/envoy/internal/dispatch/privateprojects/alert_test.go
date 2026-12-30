//go:build unix

package privateprojects

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func (r *countRig) clickedAgo(t *testing.T, ago time.Duration) {
	t.Helper()
	r.exec(t, fmt.Sprintf(`update project_privacy_preparations
		set asked_at = clock_timestamp() - make_interval(secs => %d) where project_key = 'ONE'`, int(ago.Seconds())))
}

func (r *countRig) namedLate(t *testing.T) []string {
	t.Helper()
	line, found := logtest.LineWhere(logtest.JSONLines(t, r.logs.String()), func(line map[string]any) bool { return line["message"] == lateLine })
	require.True(t, found, "the alert's line is not there: %s", r.logs.String())
	require.Equal(t, "WARNING", line["severity"])
	require.Equal(t, "ONE", line["project"])
	return strings.Split(fmt.Sprint(line["missing"]), ", ")
}

func (r *countRig) restartedProcess() {
	r.logs = &logtest.Buffer{}
	r.config.Logger = slog.New(logging.NewCloudHandler(r.logs))
	r.count = r.start()
}

func (r *countRig) timerAt(t *testing.T, stage string, ago time.Duration) {
	t.Helper()
	r.clickedAgo(t, ago)
	r.count.nameTheLate(t.Context())
	t.Logf("the alert's timer logged (%s, %s after the click):\n%s", stage, ago, r.logs.String())
}

func TestAProjectThatGoesPrivateForTooLongIsNamed(t *testing.T) {
	t.Parallel()
	t.Run("NATS is away since the click", func(t *testing.T) {
		t.Parallel()
		r := newCountRig(t)
		r.click(t, model.ProjectPrivate)
		r.report(t)
		require.Empty(t, r.count.Missing("ONE", r.newestRevision(t, "ONE"), 29*time.Minute))
		require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))
		r.timerAt(t, "NATS away", 89*time.Minute)
		require.NotContains(t, r.logs.String(), lateLine)
		r.timerAt(t, "NATS away", 91*time.Minute)
		require.Equal(t, []string{missingEnvoy}, r.namedLate(t))
		r.restartedProcess()
		r.timerAt(t, "NATS away, restarted", 60*time.Minute)
		require.NotContains(t, r.logs.String(), lateLine)
		r.timerAt(t, "NATS away, restarted at minute 60", 91*time.Minute)
		require.Equal(t, []string{missingEnvoy}, r.namedLate(t))
	})
	t.Run("a listed store has not reported", func(t *testing.T) {
		t.Parallel()
		r := newCountRig(t)
		r.begun(t)
		r.exec(t, `delete from project_privacy_acks`)
		r.run(t, envoyWait+natsgrant.PrivateProjectsCopiesEvery)
		r.timerAt(t, "a store has not reported", 89*time.Minute)
		require.NotContains(t, r.logs.String(), lateLine)
		r.timerAt(t, "a store has not reported", 91*time.Minute)
		require.Equal(t, []string{"sessions"}, r.namedLate(t))
	})
	t.Run("a project that is private, public or never clicked", func(t *testing.T) {
		t.Parallel()
		r := newCountRig(t)
		r.timerAt(t, "never clicked", 91*time.Minute)
		r.click(t, model.ProjectPrivate)
		r.exec(t, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			select project_key, revision + 1, 'committed', asked_by, asked_at from project_privacy_preparations where project_key = 'ONE'`)
		r.timerAt(t, "private", 91*time.Minute)
		r.click(t, model.ProjectPublic)
		r.timerAt(t, "public", 91*time.Minute)
		require.NotContains(t, r.logs.String(), lateLine)
	})
}

func TestALateProjectIsNamedAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.click(t, model.ProjectPrivate)
	r.clickedAgo(t, 91*time.Minute)
	r.exec(t, `alter table project_privacy_acks rename to acks_away`)
	require.Equal(t, r.clock.Now().Add(time.Minute), r.count.nameTheLate(t.Context()))
	require.NotContains(t, r.logs.String(), lateLine)
	require.Contains(t, r.logs.String(), lateUnreadLine)
	r.exec(t, `alter table acks_away rename to project_privacy_acks`)
	r.count.nameTheLate(t.Context())
	require.Equal(t, []string{missingEnvoy, "sessions"}, r.namedLate(t))
}

func TestTheAlertsTimerRunsEachMinuteWithNoPass(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.click(t, model.ProjectPrivate)
	r.clickedAgo(t, 91*time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.count.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	for lines := range 3 {
		r.clock.AwaitArmedAt(t, "the alert's timer", r.clock.Now().Add(time.Minute))
		require.Equal(t, lines+1, strings.Count(r.logs.String(), lateLine), "the alert's timer armed its next minute before naming the late project")
		r.clock.Advance(time.Minute)
	}
}

func TestTheMessageServersAreAskedEveryTwoSecondsWithNoFurtherPass(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	asked := make(chan time.Duration, 10)
	r.answer = func(at time.Duration) (envoybus.PrivateProjectsCopies, error) {
		asked <- at
		return allCurrent, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { r.count.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	r.clicked(t)
	r.clock.AwaitArmedAt(t, "the next question to the event store", r.clock.Now().Add(15*time.Second))
	for question := range time.Duration(5) {
		require.Equal(t, question*2*time.Second-beforeEntry, testwait.Receive(t, "a question to the message servers", asked))
		r.clock.AwaitArmedAt(t, "the next question to the message servers", r.clock.Now().Add(2*time.Second))
		r.clock.Advance(2 * time.Second)
	}
}
