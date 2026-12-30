package horizontest

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestFromLineReadsAStallWarningOfEitherForm renders one stall warning, with the attributes
// warnStall logs, through each handler a horizon's warning can go through: slog's text handler,
// a Dispatch process's and the in-process tests', and logging.NewCloudHandler, which writes
// pending_for as a Go duration string and pid as a number. Each line reads as the same
// warning, which names a hold in the test's own database.
func TestFromLineReadsAStallWarningOfEitherForm(t *testing.T) {
	t.Parallel()
	const ownDatabase = "dispatch_test_ab"
	at := time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC)
	since := at.Add(-7 * time.Second)
	warning := slog.NewRecord(at, slog.LevelWarn, events.StallWarning, 0)
	warning.Add(
		"pending_for", 6*time.Second, "observed_id", int64(41), "safe_horizon", int64(40), "observer_xid", uint64(977),
		"holder", "client backend", "pid", int32(4242), "xact_start", since, "state", "idle in transaction",
		"application_name", "pgAdmin 4 - dispatch", "database", ownDatabase, "query", "select 1",
	)
	for _, row := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"a JSON warning", logging.NewCloudHandler},
		{"a text warning", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var written strings.Builder
			if err := row.handler(&written).Handle(context.Background(), warning.Clone()); err != nil {
				t.Fatal(err)
			}
			line := strings.TrimSuffix(written.String(), "\n")
			got := FromLine(line)
			if got.PendingFor != 6*time.Second || !got.At.Equal(at) || !got.HolderSince.Equal(since) ||
				!got.Named || got.Database != ownDatabase || got.Client != "application_name pgAdmin 4 - dispatch, pid 4242" {
				t.Errorf("FromLine(%q) = %+v; want pending_for 6s, at %s, xact_start %s, database %s, client pgAdmin 4 - dispatch with pid 4242",
					line, got, at.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano), ownDatabase)
			}
			if !got.heldIn(ownDatabase) {
				t.Errorf("FromLine(%q) is no hold in %s, the database it names", line, ownDatabase)
			}
			if query, found := Field(line, "query"); !found || query != "select 1" {
				t.Errorf("Field(%q, query) = %q (found %t), want select 1", line, query, found)
			}
			if name, found := Field(line, "name"); found {
				t.Errorf("Field(%q, name) = %q, found; the line has no name field", line, name)
			}
		})
	}
}

// A client chooses its application_name, so a name that holds the text "database=<the test's own
// database>" reads as that name, through either handler, and the warning names the database its
// database field holds: a hold in another database is no hold in the test's own.
func TestFromLineReadsTheDatabaseFieldAndNotAClientsName(t *testing.T) {
	t.Parallel()
	const ownDatabase = "dispatch_test_ab"
	at := time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC)
	warning := slog.NewRecord(at, slog.LevelWarn, events.StallWarning, 0)
	warning.Add(
		"pending_for", 6*time.Second, "holder", "client backend", "pid", int32(4242), "xact_start", at.Add(-7*time.Second),
		"application_name", "database="+ownDatabase+" backfill", "database", "postgres", "query", "select 1",
	)
	for _, row := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"a JSON warning", logging.NewCloudHandler},
		{"a text warning", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
	} {
		var written strings.Builder
		if err := row.handler(&written).Handle(context.Background(), warning.Clone()); err != nil {
			t.Fatal(err)
		}
		line := strings.TrimSuffix(written.String(), "\n")
		if got := FromLine(line); got.Database != "postgres" || !got.Named || got.heldIn(ownDatabase) {
			t.Errorf("%s: FromLine(%q) names the database %q (named %t, held in the own one %t); want postgres, no hold in %s",
				row.name, line, got.Database, got.Named, got.heldIn(ownDatabase), ownDatabase)
		}
	}
}

// TestSilenceEndsNoWaitOnTheHorizon: a horizon that says nothing for 4 s ends no wait on it. The
// horizon never warns and the watch has no probe. A limit on silence that is shorter than 4 s fails
// the test by name, and a longer one does not. It needs no database.
func TestSilenceEndsNoWaitOnTheHorizon(t *testing.T) {
	t.Parallel()
	const silence = 4 * time.Second
	arrived := make(chan string, 1)
	late := time.AfterFunc(silence, func() { arrived <- "the result" })
	defer late.Stop()
	what := fmt.Sprintf("a result sent after %v in which the horizon said nothing", silence)
	if got := Wait(t, what, arrived, func() []Warning { return nil }, "dispatch_test_silence", nil, nil); got != "the result" {
		t.Fatalf("Wait answered %q, want the result", got)
	}
}

// TestAWaitOnTheHorizonWakesAsItsValueIsSent: a wait returns as its value is sent, and sleeps no
// pace of its own. In a synctest bubble the clock moves only while every goroutine there is
// blocked, and each sender sends only once the wait is blocked, so a wait that slept between two
// looks at its channel moves the clock, and one that wakes on the send leaves it where it was. A
// feed read through such waits frame by frame waited one pace for every frame.
func TestAWaitOnTheHorizonWakesAsItsValueIsSent(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		began := time.Now()
		for want := range 3 {
			arrived := make(chan int, 1)
			go func() {
				synctest.Wait()
				arrived <- want
			}()
			if got := wait(t, "a value sent once the wait is blocked", arrived, &Watch{}, nil); got != want {
				t.Fatalf("wait answered %d, want %d", got, want)
			}
		}
		if moved := time.Since(began); moved != 0 {
			t.Fatalf("three waits moved the bubble's clock %v, want each to wake on its send", moved)
		}
	})
}
