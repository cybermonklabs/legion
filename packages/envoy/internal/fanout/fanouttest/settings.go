//go:build natslive

package fanouttest

import (
	"testing"
	"time"
)

// Scale is a test-only scale of the checks' settings, for a small case: the zero value keeps the
// record settings, which a record run takes, since it never builds the one file that sets a scale.
type Scale struct{ factor float64 }

// Scaled is the scale that multiplies every setting by f, between 0 and 1, which takes a setting
// below the 30 seconds a record run keeps.
func Scaled(f float64) Scale { return Scale{factor: f} }

// MarkSettings are the checks' shortened settings, marks-v-mail's test configuration, which every
// check's record run takes: each production setting the Verification names, shortened to a stated
// value of at least 30 seconds, and each re-wake interval below the setting it serves.
type MarkSettings struct {
	// NotificationsAge is ENVOY_NOTIFICATIONS' age, 72 hours in production: above twice
	// marks-v-long-stop's T of at least 5 minutes, since that check sets catch-up's keep K to it with
	// K > 2T. CopyTTL, RoleDeadline and PositionKeep, the copies' Nats-TTL, the role service's
	// unread deadline and the position bucket's keep, equal it, as in production.
	NotificationsAge, CopyTTL, RoleDeadline, PositionKeep time.Duration
	// PresenceAge is the presence key's age (Options.PresenceAge) and Heartbeat the interval a
	// session renews its presence at, below it.
	PresenceAge, Heartbeat time.Duration
	// HandBackReap is the hand-back reap interval, and AbsenceBound fan-out's absence bound, 72
	// hours in production.
	HandBackReap, AbsenceBound time.Duration
	// ReWake is the re-wake interval, 24 hours in production, below NotificationsAge, which it
	// stores the wake again within.
	ReWake time.Duration
	// EndKeyKeep and TombstoneKeep are each 96 hours in production, above the stream's age.
	EndKeyKeep, TombstoneKeep time.Duration
	// UnhandledAlert is the unhandled-copy alert's hour, IdentityPurge the hour before fan-out
	// purges an unreadable identity record or wake-key, ReconcileHeld envoy_marks_reconcile_held's
	// for, and RestoredWindow the restored-record window with envoy_marks_restored_untouched's for:
	// each an hour in production.
	UnhandledAlert, IdentityPurge, ReconcileHeld, RestoredWindow time.Duration
}

// recordSettings are the record settings, the zero scale's.
var recordSettings = MarkSettings{
	NotificationsAge: 11 * time.Minute,
	CopyTTL:          11 * time.Minute,
	RoleDeadline:     11 * time.Minute,
	PositionKeep:     11 * time.Minute,
	PresenceAge:      90 * time.Second,
	Heartbeat:        30 * time.Second,
	HandBackReap:     30 * time.Second,
	AbsenceBound:     2 * time.Minute,
	ReWake:           3 * time.Minute,
	EndKeyKeep:       15 * time.Minute,
	TombstoneKeep:    15 * time.Minute,
	UnhandledAlert:   time.Minute,
	IdentityPurge:    time.Minute,
	ReconcileHeld:    time.Minute,
	RestoredWindow:   time.Minute,
}

// Settings are the checks' settings at scale: the record settings for the zero scale, and each
// record setting times its factor for Scaled's. It fails the test at once on a non-zero scale
// unless scaleAllowed, which only the markcheck package's one file under its scaled build tag sets,
// so a record run, which lacks that file, never runs scaled.
func Settings(t testing.TB, scaleAllowed bool, scale Scale) MarkSettings {
	t.Helper()
	if scale == (Scale{}) {
		return recordSettings
	}
	if !scaleAllowed {
		t.Fatalf("the scale %v is set, and only a scaled build may set one: a record run takes the record settings", scale.factor)
	}
	if scale.factor <= 0 || scale.factor >= 1 {
		t.Fatalf("the scale %v is not between 0 and 1", scale.factor)
	}
	s := recordSettings
	for _, setting := range s.all() {
		*setting = time.Duration(float64(*setting) * scale.factor)
	}
	return s
}

// Longest is the longest of the settings, which bounds a wait that spans any of them.
func (s MarkSettings) Longest() time.Duration {
	var longest time.Duration
	for _, setting := range s.all() {
		longest = max(longest, *setting)
	}
	return longest
}

func (s *MarkSettings) all() []*time.Duration {
	return []*time.Duration{
		&s.NotificationsAge, &s.CopyTTL, &s.RoleDeadline, &s.PositionKeep, &s.PresenceAge, &s.Heartbeat,
		&s.HandBackReap, &s.AbsenceBound, &s.ReWake, &s.EndKeyKeep, &s.TombstoneKeep, &s.UnhandledAlert,
		&s.IdentityPurge, &s.ReconcileHeld, &s.RestoredWindow,
	}
}
