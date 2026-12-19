package horizontest

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/logging"
)

// TestFromLineReadsAStallWarningOfEitherForm renders one stall warning, with the attributes
// warnStall logs, through each handler a horizon's warning goes through: logging.NewCloudHandler,
// a Dispatch process's, which writes pending_for as a Go duration string and pid as a number, and
// slog's text handler, an earlier build's and the in-process tests'. Each line reads as the same
// warning, which the own-hold rule judges.
func TestFromLineReadsAStallWarningOfEitherForm(t *testing.T) {
	t.Parallel()
	const ownDatabase = "dispatch_test_ab"
	// Whole milliseconds, the precision slog's text handler writes a time at.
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
			if !got.ownHold(ownDatabase) {
				t.Errorf("FromLine(%q) is no own hold of %s, which a hold of 6s in it is", line, ownDatabase)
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
// database field holds: a hold in another database is no own hold.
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
		if got := FromLine(line); got.Database != "postgres" || !got.Named || got.ownHold(ownDatabase) {
			t.Errorf("%s: FromLine(%q) names the database %q (named %t, own hold %t); want postgres, no own hold of %s",
				row.name, line, got.Database, got.Named, got.ownHold(ownDatabase), ownDatabase)
		}
	}
}
