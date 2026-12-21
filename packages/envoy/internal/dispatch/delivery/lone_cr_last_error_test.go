package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/lonecr"
)

func legacyLastError(message string) string {
	if len(message) <= maxLastErrorLength {
		return message
	}
	return message[:maxLastErrorLength] + lastErrorMarker(len(message))
}

func lastErrorMarker(n int) string { return fmt.Sprintf(" ... (truncated from %d bytes)", n) }

func TestReconcileErrorKeepsStorableLegacyCuts(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	reconciledAt := time.Date(2026, 9, 3, 12, 1, 0, 0, time.UTC)
	if err := RecordReconcileSuccess(ctx, pool, reconciledAt); err != nil {
		t.Fatalf("RecordReconcileSuccess: %v", err)
	}
	settingsConn := listenConn(t, ctx, pool, SettingsChannel)
	if _, err := pool.Exec(ctx, `update delivery_settings set last_error = 'an earlier failure' where singleton`); err != nil {
		t.Fatalf("seed an earlier last_error: %v", err)
	}
	before := latestChange(t, ctx, pool)

	read := func(t *testing.T, what string) (string, time.Time) {
		t.Helper()
		var lastError *string
		var lastReconcileAt time.Time
		if err := pool.QueryRow(ctx, `select last_error, last_reconcile_at from delivery_settings where singleton`).Scan(&lastError, &lastReconcileAt); err != nil {
			t.Fatalf("read delivery_settings %s: %v", what, err)
		}
		if lastError == nil {
			t.Fatalf("last_error %s is null", what)
		}
		return *lastError, lastReconcileAt
	}

	a := func(n int) string { return strings.Repeat("a", n) }
	rows := []struct {
		name     string
		message  string
		want     string
		refusedB bool
	}{{
		name:    "an ordinary error",
		message: "GitHub answered 502",
		want:    "GitHub answered 502",
	}, {
		name:    "an interior lone CR",
		message: "status 422: SIDEAAA\rSIDEBBB",
		want:    "status 422: SIDEAAA\nSIDEBBB",
	}, {
		name:    "a CRLF, an LF and a literal backslash-r",
		message: "status 422: SIDECCC\r\nSIDEDDD\nSIDE\\rEEE",
		want:    "status 422: SIDECCC\r\nSIDEDDD\nSIDE\\rEEE",
	}, {
		name:    "a valid legacy cut",
		message: a(5000),
		want:    a(maxLastErrorLength) + lastErrorMarker(5000),
	}, {
		name:    "a CRLF across the legacy cut",
		message: a(maxLastErrorLength-1) + "\r\n" + a(999),
		want:    a(maxLastErrorLength-1) + "\n" + lastErrorMarker(5000),
	}, {
		name:    "a valid prefix whose omitted suffix holds U+0000 and invalid UTF-8",
		message: a(maxLastErrorLength) + "\x00\xff" + a(10),
		want:    a(maxLastErrorLength) + lastErrorMarker(maxLastErrorLength+12),
	}, {
		name:     "a character the legacy cut splits",
		message:  a(maxLastErrorLength-1) + "é" + a(100),
		want:     a(maxLastErrorLength-1) + lastErrorMarker(maxLastErrorLength+101),
		refusedB: true,
	}, {
		name:     "U+0000 and invalid UTF-8 in an uncut error",
		message:  "status 502: a\x00b\xffc\rd",
		want:     "status 502: a\uFFFDb\uFFFDc\nd",
		refusedB: true,
	}, {
		name:     "a repair that grows past the budget",
		message:  a(maxLastErrorLength-10) + strings.Repeat("\x00", 10),
		want:     a(maxLastErrorLength-10) + strings.Repeat("\uFFFD", 3) + lastErrorMarker(maxLastErrorLength+20),
		refusedB: true,
	}, {
		name:     "a repair that shrinks an invalid run to fit",
		message:  a(3000) + strings.Repeat("\xff", 2000),
		want:     a(3000) + "\uFFFD",
		refusedB: true,
	}, {
		name:     "a CRLF across a repaired cut",
		message:  "\x00" + a(maxLastErrorLength-4) + "\r\n" + a(10),
		want:     "\uFFFD" + a(maxLastErrorLength-4) + "\n" + lastErrorMarker(maxLastErrorLength+11),
		refusedB: true,
	}}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			prior, _ := read(t, "before the write")
			legacy := legacyLastError(row.message)
			_, legacyErr := pool.Exec(ctx, `update delivery_settings set last_error = $1 where singleton`, legacy)
			var refused *pgconn.PgError
			switch {
			case row.refusedB && !(errors.As(legacyErr, &refused) && refused.Code == "22021"):
				t.Fatalf("the legacy value's write = %v, want Postgres's 22021 refusal", legacyErr)
			case !row.refusedB && legacyErr != nil:
				t.Fatalf("the legacy value's write: %v", legacyErr)
			case !row.refusedB && lonecr.LoneCRLineFeeds(legacy) != row.want:
				t.Fatalf("the row's want differs from the legacy value by more than its lone CRs")
			}
			if row.refusedB {
				if stored, _ := read(t, "after the refused legacy write"); stored != prior {
					t.Fatalf("the refused legacy write changed last_error")
				}
			}

			if err := RecordReconcileError(ctx, pool, row.message); err != nil {
				t.Fatalf("RecordReconcileError: %v", err)
			}
			stored, lastReconcileAt := read(t, "after RecordReconcileError")
			if stored != row.want {
				t.Fatalf("last_error = …%q (%d bytes), want …%q (%d bytes)", stored[max(0, len(stored)-60):], len(stored), row.want[max(0, len(row.want)-60):], len(row.want))
			}
			if !text.Storable(stored) || lonecr.HoldsALoneCR(stored) {
				t.Fatalf("last_error is storable %v and holds a lone CR %v", text.Storable(stored), lonecr.HoldsALoneCR(stored))
			}
			if !lastReconcileAt.Equal(reconciledAt) {
				t.Fatalf("last_reconcile_at = %v, want %v kept", lastReconcileAt, reconciledAt)
			}
		})
	}

	t.Run("the pass's failure is cut once", func(t *testing.T) {
		(&Reconcile{pool: pool}).fail(ctx, errors.New(a(5000)))
		if stored, _ := read(t, "after the pass's failure"); stored != a(maxLastErrorLength)+lastErrorMarker(5000) {
			t.Fatalf("last_error = …%q (%d bytes), want %d bytes and the marker of 5000", stored[max(0, len(stored)-60):], len(stored), maxLastErrorLength)
		}
	})

	t.Run("a write that fails for another reason", func(t *testing.T) {
		prior, _ := read(t, "before the write")
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := RecordReconcileError(cancelled, pool, "status 422: SIDEAAA\rSIDEBBB"); !errors.Is(err, context.Canceled) {
			t.Fatalf("RecordReconcileError on a cancelled context = %v, want context.Canceled", err)
		}
		if stored, _ := read(t, "after the failed write"); stored != prior {
			t.Fatalf("the failed write changed last_error")
		}
	})

	if changes := changesAfter(t, ctx, pool, before); len(changes) != 0 {
		t.Fatalf("the writes logged %+v, want nothing", changes)
	}
	if extra := notifiedBeforeMarker(t, ctx, pool, settingsConn, SettingsChannel); extra != nil {
		t.Fatalf("the writes notified %s: %s", SettingsChannel, extra.Payload)
	}
}

func TestReconcileErrorNotificationKeepsItsSQLCut(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	conn := listenConn(t, ctx, pool, "delivery_freshness")
	message := strings.Repeat("é", 999) + "\r\n" + strings.Repeat("b", 10)
	if err := RecordReconcileError(ctx, pool, message); err != nil {
		t.Fatalf("RecordReconcileError: %v", err)
	}
	notification := nextNotification(t, conn, "the notification of the error")
	var payload freshnessPayload
	if err := json.Unmarshal([]byte(notification.Payload), &payload); err != nil {
		t.Fatalf("decode the notification: %v", err)
	}
	if want := strings.Repeat("é", 999) + "\r"; payload.LastError == nil || *payload.LastError != want {
		t.Fatalf("the notification's last_error is not the first 1,000 characters of the stored error, its last a CR")
	}
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if settings.LastError == nil || *settings.LastError != message {
		t.Fatalf("the stored last_error is not the whole error with its CRLF")
	}
}
