package session

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

func TestStateOfAtItsBoundaries(t *testing.T) {
	t.Parallel()
	const (
		live    = 5 * time.Minute
		horizon = time.Hour
	)
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		age  time.Duration
		want State
	}{
		{"just inside the live window", live - time.Millisecond, Live},
		{"exactly the live window", live, Live},
		{"just past the live window", live + time.Millisecond, Unresponsive},
		{"inside the gone horizon", horizon - time.Minute, Unresponsive},
		{"exactly the gone horizon", horizon, Unresponsive},
		{"just past the gone horizon", horizon + time.Millisecond, Gone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entry := SessionEntry{Port: 1, UpdatedAt: now.Add(-tc.age).UnixMilli()}
			if got := StateOf(entry, now, live, horizon); got != tc.want {
				t.Fatalf("StateOf(a record %v old) = %s, want %s", tc.age, got, tc.want)
			}
		})
	}
}

func TestStateOfARecordWithNoRegistrationTimeIsGone(t *testing.T) {
	t.Parallel()
	if got := StateOf(SessionEntry{Port: 1}, time.Now(), LiveWindow, GoneHorizon); got != Gone {
		t.Fatalf("StateOf(a record with no updated_at) = %s, want %s", got, Gone)
	}
}

func statedRegistry(t *testing.T, now time.Time) *SessionRegistry {
	t.Helper()
	const bucket = 2 * time.Hour
	r := newTestRegistry(bucket)
	r.now = func() time.Time { return now }
	rows := map[string]cachedSession{}
	for id, age := range map[string]time.Duration{
		"ses_live":         time.Minute,
		"ses_unresponsive": 30 * time.Minute,
		"ses_gone":         90 * time.Minute,
	} {
		rows[id] = cachedSession{
			entry:     SessionEntry{Port: len(id), UpdatedAt: now.Add(-age).UnixMilli()},
			expiresAt: now.Add(bucket - age),
		}
	}
	hold(t, r, rows)
	return r
}

func TestListCarriesTheStateAndAnswersUnresponsiveRowsOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	r := statedRegistry(t, now)

	live, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(live) != 1 || live[0].SessionID != "ses_live" || live[0].State != Live {
		t.Fatalf("List() = %+v, want ses_live alone, live", live)
	}
	if want := now.Add(-time.Minute).UnixMilli(); live[0].UpdatedAt != want {
		t.Fatalf("the live row's last registration = %d, want %d", live[0].UpdatedAt, want)
	}

	all, err := r.List(IncludeUnresponsive())
	if err != nil {
		t.Fatalf("List(IncludeUnresponsive): %v", err)
	}
	if len(all) != 2 || all[0].SessionID != "ses_live" || all[1].SessionID != "ses_unresponsive" {
		t.Fatalf("List(IncludeUnresponsive) = %+v, want ses_live and ses_unresponsive", all)
	}
	if all[1].State != Unresponsive {
		t.Fatalf("the stalled row's state = %s, want %s", all[1].State, Unresponsive)
	}
	if want := now.Add(-30 * time.Minute).UnixMilli(); all[1].UpdatedAt != want {
		t.Fatalf("the stalled row's last registration = %d, want %d", all[1].UpdatedAt, want)
	}
}

func TestLookupTellsAnUnresponsiveSessionFromAGoneOne(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	r := statedRegistry(t, now)

	for id, want := range map[string]State{"ses_live": Live, "ses_unresponsive": Unresponsive, "ses_gone": Gone} {
		entry, state := r.Lookup(id)
		if state != want {
			t.Fatalf("Lookup(%s) = %s, want %s", id, state, want)
		}
		if entry.UpdatedAt == 0 {
			t.Fatalf("Lookup(%s) answered no record, so no caller can say when it was last seen", id)
		}
	}
	entry, state := r.Lookup("ses_never_registered")
	if state != Gone || entry.Port != 0 {
		t.Fatalf("Lookup(an id with no record) = %+v, %s; want the zero record and %s", entry, state, Gone)
	}
	if _, err := r.Get("ses_never_registered"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(an id with no record) = %v, want ErrKeyNotFound", err)
	}
	if got, err := r.Get("ses_unresponsive"); err != nil || got.Port == 0 {
		t.Fatalf("Get(a stalled session) = %+v, %v; want its entry, which is why a caller that must not take it for live asks Lookup", got, err)
	}
}

func TestLiveCountCountsOnlyLiveRowsUnderALongBucketMaximumAge(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	r := statedRegistry(t, now)
	if live, size := r.LiveCount(), r.CacheSize(); live != 1 || size != 3 {
		t.Fatalf("LiveCount %d of CacheSize %d; want 1 live row of the 3 the bucket still holds", live, size)
	}
}
