//go:build unix

package privateprojects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/privacyentry"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	envoyWait   = 30 * time.Minute
	beforeEntry = 10 * time.Minute
	listStore   = "the-lists-store"
	never       = time.Duration(0)
)

var (
	errNoAnswer = errors.New("no answer in this test")
	allCurrent  = envoybus.PrivateProjectsCopies{Leader: "n1", LeaderSince: time.Date(2026, 12, 28, 3, 0, 0, 7, time.UTC)}
)

type countRig struct {
	*rig
	clock      *clocktest.Fake
	entryRead  time.Time
	config     CountConfig
	count      *Count
	synced     envoybus.PrivateProjectsSync
	privacy    map[string]access.ProjectPrivacy
	held       atomic.Pointer[envoybus.StoredPrivateProject]
	answer     func(at time.Duration) (envoybus.PrivateProjectsCopies, error)
	restricted bool
	own        string
	ownErr     error
	checking   func()
	since      time.Time
}

func quietly(time.Duration) (envoybus.PrivateProjectsCopies, error) { return allCurrent, nil }

func newCountRig(t *testing.T) *countRig {
	t.Helper()
	r := &countRig{
		rig:       &rig{database: storetest.Open(t), logs: &logtest.Buffer{}},
		entryRead: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC),
		synced:    envoybus.PrivateProjectsSync{Compared: true, StoreID: listStore},
		answer:    quietly, restricted: true, checking: func() {},
	}
	t.Cleanup(func() { t.Log("the count logged:\n" + r.logs.String()) })
	r.exec(t, `insert into people (email, member_kind) values ('olga@example.com', 'full')`)
	r.create(t, "ONE", owner)
	r.clock = clocktest.New(r.entryRead.Add(-beforeEntry))
	r.config = CountConfig{
		DB: r.database.Pool, Events: events.NewBroker(), Wait: envoyWait, Stores: []string{"sessions"},
		Restricted: func(context.Context) (bool, error) { return r.restricted, nil },
		Checks: func(since time.Time) []access.SwitchCondition {
			r.since = since
			return []access.SwitchCondition{func(context.Context, pgx.Tx, string, int64) (string, error) {
				r.checking()
				return r.own, r.ownErr
			}}
		},
		Clock: r.clock, Logger: slog.New(logging.NewCloudHandler(r.logs)),
	}
	r.count = r.start()
	return r
}

func (r *countRig) start() *Count {
	count := NewCount(r.config)
	count.copies = func(context.Context) (envoybus.PrivateProjectsCopies, error) { return r.answer(r.at()) }
	count.confirm = func(_ context.Context, _, storeID string, expected envoybus.StoredPrivateProject) (bool, error) {
		held := r.held.Load()
		return held != nil && storeID == listStore && held.Revision == expected.Revision, nil
	}
	count.lockWait = time.Minute
	return count
}

func (r *countRig) at() time.Duration { return r.clock.Now().Sub(r.entryRead) }

func (r *countRig) click(t *testing.T, visibility string) {
	t.Helper()
	r.setVisibility(t, "ONE", visibility)
	r.read(t)
}

func (r *countRig) read(t *testing.T) {
	t.Helper()
	privacy, err := access.ReadPrivacy(t.Context(), r.database.Pool, nil)
	require.NoError(t, err)
	r.privacy = privacy
}

func (r *countRig) writeEntry() {
	entry := envoybus.StoredPrivateProject{Revision: 1, Entry: envoybus.PrivateProjectEntry{
		Revision: r.privacy["ONE"].Newest, State: privacyentry.Preparing, SlackChannels: []string{},
	}}
	if held := r.held.Load(); held != nil {
		entry.Revision = held.Revision + 1
	}
	r.held.Store(&entry)
}

func (r *countRig) readEntry() {
	r.synced.Entries = map[string]envoybus.StoredPrivateProject{}
	if held := r.held.Load(); held != nil {
		r.synced.Entries["ONE"] = *held
	}
}

func (r *countRig) report(t *testing.T) {
	t.Helper()
	r.exec(t, `insert into project_privacy_acks (project_key, revision, store, held, acked_at)
		select project_key, max(revision), 'sessions', 'held', now() from project_privacy_preparations
		where project_key = 'ONE' group by project_key`)
}

func (r *countRig) pass(t *testing.T) {
	t.Helper()
	r.count.Pass(t.Context(), r.synced, r.privacy)
}

func (r *countRig) step(t *testing.T, d time.Duration) {
	t.Helper()
	r.clock.Advance(d)
	r.count.askServers(t.Context())
	r.pass(t)
}

func (r *countRig) run(t *testing.T, to time.Duration) {
	t.Helper()
	for r.at() < to {
		r.step(t, natsgrant.PrivateProjectsCopiesEvery)
	}
	require.Equal(t, to, r.at(), "control: the questions' steps do not meet the time asked for")
}

func (r *countRig) privateAt(t *testing.T, until time.Duration) time.Duration {
	t.Helper()
	for r.at() < until {
		r.step(t, natsgrant.PrivateProjectsCopiesEvery)
		if strings.Contains(r.logs.String(), privateLine) {
			require.Contains(t, r.newestRow(t, "ONE"), " committed")
			return r.at()
		}
	}
	r.requireGoingPrivate(t)
	return never
}

func (r *countRig) requireGoingPrivate(t *testing.T) {
	t.Helper()
	require.Equal(t, "private", r.visibility(t, "ONE"))
	require.Contains(t, r.newestRow(t, "ONE"), " preparing")
}

func (r *countRig) clicked(t *testing.T) {
	t.Helper()
	r.click(t, model.ProjectPrivate)
	r.report(t)
	r.pass(t)
}

func (r *countRig) begun(t *testing.T) {
	t.Helper()
	r.clicked(t)
	r.run(t, 0)
	r.writeEntry()
	r.readEntry()
	r.pass(t)
}

func (r *countRig) beginnings(t *testing.T) []string {
	t.Helper()
	return beginningsIn(t, r.logs)
}

func beginningsIn(t *testing.T, logs *logtest.Buffer) []string {
	t.Helper()
	reasons := []string{}
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["message"] == countLine && line["project"] == "ONE" {
			reasons = append(reasons, fmt.Sprint(line["reason"]))
		}
	}
	return reasons
}

func (r *countRig) warnings(t *testing.T) []string {
	t.Helper()
	warnings := []string{}
	for _, line := range logtest.JSONLines(t, r.logs.String()) {
		if line["severity"] == "WARNING" {
			warnings = append(warnings, fmt.Sprint(line["message"], ": ", line["project"]))
		}
	}
	return warnings
}

func (r *countRig) endWaitsForItsProject(t *testing.T, meanwhile func()) {
	t.Helper()
	held := r.holdProject(t, "ONE")
	r.clock.Advance(natsgrant.PrivateProjectsCopiesEvery)
	r.count.askServers(t.Context())
	end := held.queue(t, r.rig, "the end of the switch", func() { r.count.Pass(context.WithoutCancel(t.Context()), r.synced, r.privacy) })
	meanwhile()
	held.release(t, end)
}

func TestAProjectIsPrivateHalfAnHourAfterItsEntryAndTheAnswerWereRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before func(t *testing.T, r *countRig)
	}{
		{"the entry is read last", func(*testing.T, *countRig) {}},
		{"the answer restricted is stored last", func(t *testing.T, r *countRig) {
			r.restricted = false
			r.writeEntry()
			r.readEntry()
			r.run(t, -time.Minute)
			require.Empty(t, r.beginnings(t))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			published, stop := r.config.Events.Subscribe()
			defer stop()
			r.clicked(t)
			row.before(t, r)
			r.run(t, 0)
			r.restricted = true
			if r.held.Load() == nil {
				r.writeEntry()
				r.readEntry()
			}
			r.pass(t)
			r.run(t, envoyWait-2*time.Second)
			r.step(t, time.Second)
			r.requireGoingPrivate(t)
			require.Empty(t, r.count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait-time.Second), "the page names something while the time still runs")
			r.step(t, time.Second)
			require.Contains(t, r.newestRow(t, "ONE"), " committed")
			require.Equal(t, "private", r.visibility(t, "ONE"))
			require.Equal(t, "project.access_changed", fmt.Sprint(testwait.Receive(t, "the event of the end", published).Type))
			require.Len(t, r.beginnings(t), 1)
			var clicked time.Time
			require.NoError(t, r.database.Pool.QueryRow(t.Context(),
				`select asked_at from project_privacy_preparations where project_key = 'ONE' order by revision limit 1`).Scan(&clicked))
			require.False(t, r.since.Before(clicked), "the database is asked for what was open at %s, before the click at %s", r.since, clicked)
		})
	}
}

func TestEachMissingConditionAloneHoldsBackPrivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, missing string
		hold, free    func(t *testing.T, r *countRig)
	}{
		{"a listed store has not reported this click", "sessions",
			func(t *testing.T, r *countRig) { r.exec(t, `delete from project_privacy_acks`) },
			func(t *testing.T, r *countRig) { r.report(t) }},
		{"a listed store has reported an earlier click", "sessions",
			func(t *testing.T, r *countRig) {
				r.exec(t, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
					values ('ONE', 1, 'preparing', 'olga@example.com', now())`)
				r.exec(t, `update project_privacy_acks set revision = 1`)
			},
			func(t *testing.T, r *countRig) { r.report(t) }},
		{"the database's own check has found something", missingOwnCheck,
			func(_ *testing.T, r *countRig) { r.own = missingOwnCheck },
			func(_ *testing.T, r *countRig) { r.own = "" }},
		{"the database's own check fails", missingOwnCheck,
			func(_ *testing.T, r *countRig) { r.ownErr = errNoAnswer },
			func(_ *testing.T, r *countRig) { r.ownErr = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.begun(t)
			row.hold(t, r)
			require.Equal(t, never, r.privateAt(t, envoyWait+time.Minute))
			require.Equal(t, []string{row.missing}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))
			r.clickedAgo(t, 91*time.Minute)
			r.count.nameTheLate(t.Context())
			require.Equal(t, []string{row.missing}, r.namedLate(t))
			row.free(t, r)
			require.Equal(t, envoyWait+time.Minute+natsgrant.PrivateProjectsCopiesEvery, r.privateAt(t, 2*envoyWait))
		})
	}
}

func TestAPartThatIsNotWiredEndsNoSwitch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, missing string
		without       func(config *CountConfig)
	}{
		{"the waiting time", missingEnvoy, func(config *CountConfig) { config.Wait = 0 }},
		{"the answer that something is private", missingEnvoy, func(config *CountConfig) { config.Restricted = nil }},
		{"the database's own check", missingOwnCheck, func(config *CountConfig) { config.Checks = nil }},
		{"a database's own check that holds none", missingOwnCheck, func(config *CountConfig) {
			config.Checks = func(time.Time) []access.SwitchCondition { return nil }
		}},
		{"the listed stores", missingStores, func(config *CountConfig) { config.Stores = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			row.without(&r.config)
			r.count = r.start()
			r.begun(t)
			require.Equal(t, never, r.privateAt(t, envoyWait+2*time.Minute))
			r.clickedAgo(t, 91*time.Minute)
			r.count.nameTheLate(t.Context())
			require.Equal(t, []string{row.missing}, r.namedLate(t))
		})
	}
}

func TestWithNoWaitingTimeSetEnvoyIsNamedFromThirtyMinutesAfterTheClick(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		reaches func(t *testing.T, r *countRig)
	}{
		{"its entry is not on the list", func(t *testing.T, r *countRig) { r.clicked(t) }},
		{"the list was not compared", func(t *testing.T, r *countRig) {
			r.synced.Compared = false
			r.clicked(t)
		}},
		{"no message server answers", func(t *testing.T, r *countRig) {
			r.answer = silentIn(-beforeEntry, 24*time.Hour)
			r.begun(t)
		}},
		{"only the waiting time is missing", func(t *testing.T, r *countRig) {
			r.begun(t)
			r.run(t, time.Minute)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.config.Wait = 0
			r.count = r.start()
			row.reaches(t, r)
			require.Empty(t, r.count.Missing("ONE", r.newestRevision(t, "ONE"), 30*time.Minute-time.Nanosecond))
			require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), 30*time.Minute))
		})
	}
}

func TestASecondClickOnPrivateChangesNoCount(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.begun(t)
	r.run(t, 10*time.Minute)
	before := r.newestRow(t, "ONE")
	r.click(t, model.ProjectPrivate)
	require.Equal(t, before, r.newestRow(t, "ONE"))
	require.Equal(t, envoyWait, r.privateAt(t, 2*envoyWait))
	require.Len(t, r.beginnings(t), 1)
}

func TestAProjectMadePublicWhileItsEndWaitsStaysPublic(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.begun(t)
	r.run(t, envoyWait-natsgrant.PrivateProjectsCopiesEvery)
	held := r.holdProject(t, "ONE")
	r.clock.Advance(natsgrant.PrivateProjectsCopiesEvery)
	r.count.askServers(t.Context())
	end := held.queue(t, r.rig, "the end of the switch", func() { r.count.Pass(context.WithoutCancel(t.Context()), r.synced, r.privacy) })
	_, _, err := access.SetVisibility(t.Context(), held.tx, events.NewBroker(), "ONE", model.ProjectPublic, model.Actor{Kind: "user", ID: owner})
	require.NoError(t, err)
	require.NoError(t, held.tx.Commit(t.Context()))
	testwait.Receive(t, "the end that waited for the project's lock", end)
	r.count.mu.Lock()
	_, kept := r.count.counts["ONE"]
	r.count.mu.Unlock()
	require.False(t, kept, "the superseded switch is still counted")
	r.read(t)
	for range 10 {
		r.step(t, natsgrant.PrivateProjectsCopiesEvery)
	}
	require.Equal(t, "public", r.visibility(t, "ONE"))
	require.Contains(t, r.newestRow(t, "ONE"), " cancelled")
	require.NotContains(t, r.logs.String(), privateLine)
}

func TestOnOffAndOnAgainCountsFromTheLastEntry(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.begun(t)
	r.run(t, 10*time.Minute)
	r.click(t, model.ProjectPublic)
	r.synced.Entries = nil
	r.pass(t)
	r.click(t, model.ProjectPrivate)
	r.pass(t)
	r.report(t)
	r.run(t, 12*time.Minute)
	r.writeEntry()
	r.readEntry()
	r.pass(t)
	require.Equal(t, 12*time.Minute+envoyWait, r.privateAt(t, 2*envoyWait))
	require.Len(t, r.beginnings(t), 2)
}

func TestANewClickNamesNothingThatAnEarlierOneWaitedFor(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.begun(t)
	r.own = missingOwnCheck
	require.Equal(t, never, r.privateAt(t, envoyWait+time.Minute))
	earlier := r.newestRevision(t, "ONE")
	require.Equal(t, []string{missingOwnCheck}, r.count.Missing("ONE", earlier, envoyWait), "control: the earlier click's count is through")
	r.setVisibility(t, "ONE", model.ProjectPublic)
	r.setVisibility(t, "ONE", model.ProjectPrivate)
	newest := r.newestRevision(t, "ONE")
	require.NotEqual(t, earlier, newest)
	require.Empty(t, r.count.Missing("ONE", newest, 0), "before the next pass the page names what the earlier click waited for")
	require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", newest, envoyWait), "no pass has counted the new click for 30 minutes")
	r.report(t)
	r.clickedAgo(t, 91*time.Minute)
	r.count.nameTheLate(t.Context())
	require.Equal(t, []string{missingEnvoy}, r.namedLate(t), "the alert names what the earlier click waited for")
}

func TestARestartCountsAgain(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.begun(t)
	r.run(t, 29*time.Minute)
	r.count = r.start()
	r.pass(t)
	require.Equal(t, 29*time.Minute+2*natsgrant.PrivateProjectsCopiesEvery+envoyWait, r.privateAt(t, 2*envoyWait+time.Minute),
		"the new process's second answer is its first quiet one")
}

func TestAnEntryWrittenAgainAfterItsLastReadEndsNoSwitch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, r *countRig)
	}{
		{"while Dispatch's own check runs", func(t *testing.T, r *countRig) {
			r.checking = r.writeEntry
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
			r.checking = func() {}
		}},
		{"while the end waits for the project's lock", func(t *testing.T, r *countRig) {
			r.endWaitsForItsProject(t, r.writeEntry)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.begun(t)
			r.run(t, envoyWait-natsgrant.PrivateProjectsCopiesEvery)
			row.end(t, r)
			r.requireGoingPrivate(t)
			require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))
			r.readEntry()
			r.pass(t)
			require.Equal(t, 2*envoyWait, r.privateAt(t, 3*envoyWait))
			require.Len(t, r.beginnings(t), 2)
		})
	}
}

func TestAnEntryThatEnvoyDoesNotConfirmIsLoggedAndNamedWithItsCause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, cause string
		confirm     func(r *countRig) func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error)
	}{
		{"the read is refused", errNoAnswer.Error(), func(*countRig) func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
			return func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
				return false, errNoAnswer
			}
		}},
		{"the read takes longer than its time", context.DeadlineExceeded.Error(), func(*countRig) func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
			return func(ctx context.Context, _, _ string, _ envoybus.StoredPrivateProject) (bool, error) {
				<-ctx.Done()
				return true, nil
			}
		}},
		{"another entry stands", "the entry on Envoy's list is not the one that was counted", func(*countRig) func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
			return func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) { return false, nil }
		}},
		{"the waiting time stops meanwhile", errStoppedLate.Error(), func(r *countRig) func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
			return func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
				r.count.mu.Lock()
				defer r.count.mu.Unlock()
				r.count.quiet.asked = r.count.quiet.asked.Add(-time.Minute)
				return true, nil
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.begun(t)
			r.run(t, envoyWait-natsgrant.PrivateProjectsCopiesEvery)
			confirm := r.count.confirm
			r.count.confirm = row.confirm(r)
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
			r.requireGoingPrivate(t)
			r.pass(t)
			r.count.confirm = confirm
			require.Equal(t, []string{unconfirmedLine + ": ONE"}, r.warnings(t), "one line for an entry that is not confirmed twice in a row")
			line, _ := logtest.LineWhere(logtest.JSONLines(t, r.logs.String()), func(line map[string]any) bool { return line["message"] == unconfirmedLine })
			require.Contains(t, fmt.Sprint(line["error"]), row.cause)
			if row.cause != errStoppedLate.Error() {
				r.clickedAgo(t, 91*time.Minute)
				r.count.nameTheLate(t.Context())
				require.Equal(t, []string{missingEnvoy}, r.namedLate(t))
				late, _ := logtest.LineWhere(logtest.JSONLines(t, r.logs.String()), func(line map[string]any) bool { return line["message"] == lateLine })
				require.Contains(t, fmt.Sprint(late["envoy"]), row.cause, "the alert does not say why Envoy is missing")
			}
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
		})
	}
}

func TestAnEndThatFailsForgetsWhyEnvoyDidNotConfirm(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.begun(t)
	r.run(t, envoyWait-natsgrant.PrivateProjectsCopiesEvery)
	r.count.confirm = func(context.Context, string, string, envoybus.StoredPrivateProject) (bool, error) {
		return false, errNoAnswer
	}
	r.step(t, natsgrant.PrivateProjectsCopiesEvery)
	require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait))
	r.ownErr = errors.New("the own check fails in this test")
	r.step(t, natsgrant.PrivateProjectsCopiesEvery)
	r.clickedAgo(t, 91*time.Minute)
	r.count.nameTheLate(t.Context())
	require.Equal(t, []string{missingOwnCheck}, r.namedLate(t))
	late, _ := logtest.LineWhere(logtest.JSONLines(t, r.logs.String()), func(line map[string]any) bool { return line["message"] == lateLine })
	require.Empty(t, late["envoy"], "the alert gives Envoy's cause of an earlier end for one that Dispatch's own check held back")
	r.ownErr = nil
	r.step(t, natsgrant.PrivateProjectsCopiesEvery)
	require.Equal(t, []string{unconfirmedLine + ": ONE", unfinishedLine + ": ONE", lateLine + ": ONE", unconfirmedLine + ": ONE"}, r.warnings(t))
}

func TestAnEndThatFindsItsProjectHeldHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.create(t, "TWO", owner)
	r.setVisibility(t, "TWO", model.ProjectPrivate)
	r.clicked(t)
	r.exec(t, `insert into project_privacy_acks (project_key, revision, store, held, acked_at)
		select project_key, revision, 'sessions', 'held', now() from project_privacy_preparations where project_key = 'TWO'`)
	r.run(t, 0)
	r.writeEntry()
	r.readEntry()
	entry := r.synced.Entries["ONE"]
	entry.Entry.Revision = r.privacy["TWO"].Newest
	r.synced.Entries["TWO"] = entry
	r.pass(t)
	r.count.lockWait = 20 * time.Millisecond
	held := r.holdProject(t, "ONE")
	r.run(t, envoyWait)
	require.Contains(t, r.newestRow(t, "TWO"), " committed")
	r.read(t)
	r.run(t, envoyWait+time.Minute)
	r.requireGoingPrivate(t)
	require.Equal(t, []string{unfinishedLine + ": ONE"}, r.warnings(t), "one line for an end that fails the same way at each pass")
	held.release(t)
	r.step(t, natsgrant.PrivateProjectsCopiesEvery)
	require.Contains(t, r.newestRow(t, "ONE"), " committed")
}

func (r *rig) newestRevision(t *testing.T, key string) int64 {
	t.Helper()
	var revision int64
	require.NoError(t, r.database.Pool.QueryRow(t.Context(),
		`select max(revision) from project_privacy_preparations where project_key = $1`, key).Scan(&revision))
	return revision
}

func (r *rig) loseEntry(t *testing.T, key string) {
	t.Helper()
	kv, err := r.admin.KeyValue(topology.PrivateProjectsBucket)
	require.NoError(t, err)
	_, err = kv.Get(key)
	require.NoError(t, err)
	require.NoError(t, r.admin.PurgeStream("KV_"+topology.PrivateProjectsBucket,
		&nats.StreamPurgeRequest{Subject: "$KV." + topology.PrivateProjectsBucket + "." + key}))
	_, err = kv.Get(key)
	require.ErrorIs(t, err, nats.ErrKeyNotFound)
}

func (r *countRig) onTheList(t *testing.T, live *rig) *Writer {
	t.Helper()
	r.rig = live
	r.config.DB, r.config.Bucket = live.database.Pool, live.bucket
	writer := live.restarted(t)
	r.config.Logger = slog.New(logging.NewCloudHandler(live.logs))
	r.count = NewCount(r.config)
	r.count.lockWait = time.Minute
	return writer
}

func (r *countRig) writerPass(t *testing.T, writer *Writer) {
	t.Helper()
	synced, err := writer.sync(t.Context())
	require.NoError(t, err)
	r.read(t)
	r.synced = synced
	r.pass(t)
}

func TestASingleServersListCarriesACountToItsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, r *countRig, lose func())
	}{
		{"its entry stands the whole time", nil},
		{"its entry is lost and written again while Dispatch's own check runs", func(t *testing.T, r *countRig, lose func()) {
			r.checking = lose
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
			r.checking = func() {}
		}},
		{"its entry is lost and written again while the end waits for the project's lock", func(t *testing.T, r *countRig, lose func()) {
			r.endWaitsForItsProject(t, lose)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			live := newPublicRig(t)
			writer := r.onTheList(t, live)
			other, otherLogs := live.secondWriter(t)
			r.click(t, model.ProjectPrivate)
			r.report(t)
			r.count.follow([]string{"ONE"})
			for r.at() < 0 {
				r.clock.Advance(natsgrant.PrivateProjectsCopiesEvery)
				r.count.askServers(t.Context())
			}
			r.writerPass(t, writer)
			other.pass(t.Context())
			require.Equal(t, []string{"its entry is on Envoy's list"}, r.beginnings(t))
			want := envoyWait
			if row.lose != nil {
				r.run(t, envoyWait-natsgrant.PrivateProjectsCopiesEvery)
				row.lose(t, r, func() {
					live.loseEntry(t, "ONE")
					other.pass(t.Context())
				})
				require.Contains(t, otherLogs.String(), lostLine)
				r.requireGoingPrivate(t)
				r.writerPass(t, writer)
				require.Equal(t, "its entry was written again", r.beginnings(t)[1])
				want = 2 * envoyWait
			}
			require.Equal(t, want, r.privateAt(t, 3*envoyWait))
			writer.pass(t.Context())
			require.Contains(t, live.value(t, "ONE"), " committed")
		})
	}
}

func TestAPassAloneDoesNotTellThatItsRepairsAreStored(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	r.clicked(t)
	require.False(t, r.count.Compared())
	r.count.NoteCompared()
	require.True(t, r.count.Compared())
	r.synced.Compared = false
	r.pass(t)
	require.True(t, r.count.Compared(), "a later pass that compared nothing takes it back")
}
