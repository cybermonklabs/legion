package githubreads

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestGitHubReadAttemptsKeepOneRowPerReadWithTheNewestValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	attempts := NewAttempts(storetest.Open(t).Pool)
	if rows, err := attempts.All(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("an empty record reads %v, %v; want no row", rows, err)
	}

	cause := "GET https://api.github.com/app/hook/deliveries: status 503: unavailable"
	if err := attempts.Record(ctx, WebhookRedelivery, false, cause); err != nil {
		t.Fatalf("record the failed attempt: %v", err)
	}
	if err := attempts.Record(ctx, CIReconcile, true, ""); err != nil {
		t.Fatalf("record the CI reconcile's attempt: %v", err)
	}
	failed := readAttempts(t, attempts)
	if got := failed[WebhookRedelivery]; got.Succeeded || got.Cause != cause || got.At.IsZero() {
		t.Fatalf("the failed attempt reads %+v, want failed with its cause and a time", got)
	}

	if err := attempts.Record(ctx, WebhookRedelivery, true, "a cause a succeeded attempt does not keep"); err != nil {
		t.Fatalf("record the succeeded attempt: %v", err)
	}
	newest := readAttempts(t, attempts)
	if len(newest) != 2 {
		t.Fatalf("the record holds %d rows (%v), want one for each of the two reads", len(newest), newest)
	}
	got := newest[WebhookRedelivery]
	if !got.Succeeded || got.Cause != "" || got.At.Before(failed[WebhookRedelivery].At) {
		t.Fatalf("the newest attempt reads %+v, want succeeded with no cause, no earlier than %s", got, failed[WebhookRedelivery].At)
	}
	if other := newest[CIReconcile]; !other.Succeeded || other.Cause != "" {
		t.Fatalf("the other read's row reads %+v, want it as it was recorded", other)
	}
}

func readAttempts(t *testing.T, attempts *Attempts) map[Read]Recorded {
	t.Helper()
	rows, err := attempts.All(context.Background())
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	keyed := map[Read]Recorded{}
	for _, row := range rows {
		if _, twice := keyed[row.Read]; twice {
			t.Fatalf("the record holds two rows for %s: %v", row.Read, rows)
		}
		keyed[row.Read] = row
	}
	return keyed
}

func TestTheGitHubReadAttemptsTableRefusesARowHealthCannotAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	cases := []struct {
		name       string
		read       string
		succeeded  bool
		cause      *string
		constraint string
	}{{
		name:       "a cause over 1,024 bytes",
		read:       string(DeliveryReconcile),
		cause:      new(strings.Repeat("a", CauseLimit+1)),
		constraint: "github_read_attempts_cause_fits",
	}, {
		name:       "a cause over 1,024 bytes in fewer characters",
		read:       string(DeliveryReconcile),
		cause:      new(strings.Repeat("\uFFFD", 342)),
		constraint: "github_read_attempts_cause_fits",
	}, {
		name:       "a succeeded attempt with a cause",
		read:       string(ArchitectureImport),
		succeeded:  true,
		cause:      new("GET https://api.github.com/repos/acme/web: status 502: bad gateway"),
		constraint: "github_read_attempts_cause_when_failed",
	}, {
		name:       "a failed attempt without a cause",
		read:       string(ArchitectureImport),
		constraint: "github_read_attempts_cause_when_failed",
	}, {
		name:       "a read that is none of the four",
		read:       "intake",
		succeeded:  true,
		constraint: "github_read_attempts_read_check",
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := database.Pool.Exec(ctx, `insert into github_read_attempts (read, at, succeeded, cause) values ($1, now(), $2, $3)`,
				tc.read, tc.succeeded, tc.cause)
			state := store.ReadSQLState(err)
			if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != tc.constraint {
				t.Fatalf("insert error = %v, want SQLSTATE %s naming %s", err, pgerrcode.CheckViolation, tc.constraint)
			}
		})
	}
	if err := NewAttempts(database.Pool).Record(ctx, DeliveryReconcile, false, strings.Repeat("a", CauseLimit)); err != nil {
		t.Fatalf("record a cause of exactly %d bytes: %v", CauseLimit, err)
	}
}

func TestRecordingAGitHubReadAttemptNotifiesItsChannel(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	held, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection that listens: %v", err)
	}
	defer held.Release()
	listener := held.Conn()
	if _, err := listener.Exec(ctx, "listen "+Channel); err != nil {
		t.Fatalf("listen on %s: %v", Channel, err)
	}
	attempts := NewAttempts(database.Pool)
	for _, write := range []struct {
		name      string
		read      Read
		succeeded bool
		cause     string
	}{
		{"the first attempt of a read", CIReconcile, false, "GraphQL: status 502"},
		{"the next attempt of the same read", CIReconcile, true, ""},
		{"the first attempt of another read", ArchitectureImport, true, ""},
	} {
		if err := attempts.Record(ctx, write.read, write.succeeded, write.cause); err != nil {
			t.Fatalf("%s: record: %v", write.name, err)
		}
		notification, err := listener.WaitForNotification(ctx)
		if err != nil || notification.Channel != Channel || notification.Payload != string(write.read) {
			t.Fatalf("%s: notification = %+v, %v; want %s with payload %s", write.name, notification, err, Channel, write.read)
		}
	}
}
