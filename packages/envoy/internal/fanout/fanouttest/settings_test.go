//go:build natslive

package fanouttest_test

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

// fatalRecorder is t with its Fatalf recorded and the goroutine ended, as t.Fatalf does.
type fatalRecorder struct {
	testing.TB
	message string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// settingsOn runs fanouttest.Settings on a recorder of t, in a goroutine of its own, and returns
// the settings it gave and its failure, empty where it did not fail.
func settingsOn(t *testing.T, scaleAllowed bool, scale fanouttest.Scale) (fanouttest.MarkSettings, string) {
	t.Helper()
	recorder := &fatalRecorder{TB: t}
	var got fanouttest.MarkSettings
	done := make(chan struct{})
	go func() {
		defer close(done)
		got = fanouttest.Settings(recorder, scaleAllowed, scale)
	}()
	<-done
	return got, recorder.message
}

// each is every setting of s by its name.
func each(s fanouttest.MarkSettings) map[string]time.Duration {
	return map[string]time.Duration{
		"NotificationsAge": s.NotificationsAge, "CopyTTL": s.CopyTTL, "RoleDeadline": s.RoleDeadline,
		"PositionKeep": s.PositionKeep, "PresenceAge": s.PresenceAge, "Heartbeat": s.Heartbeat,
		"HandBackReap": s.HandBackReap, "AbsenceBound": s.AbsenceBound, "ReWake": s.ReWake,
		"EndKeyKeep": s.EndKeyKeep, "UnhandledAlert": s.UnhandledAlert, "TombstoneKeep": s.TombstoneKeep,
		"IdentityPurge": s.IdentityPurge, "ReconcileHeld": s.ReconcileHeld, "RestoredWindow": s.RestoredWindow,
	}
}

// The zero scale, with the scale not allowed, gives the record settings: each at least 30 seconds,
// ENVOY_NOTIFICATIONS' age at least 11 minutes, the copies' Nats-TTL, the role deadline and the
// position keep at that age, each re-wake interval below the setting it serves, and Longest the
// longest of them. A non-zero scale fails the test at Settings' start where the scale is not
// allowed, and where it is, scales every setting by its factor.
func TestTheSettingsRefuseTheScaleUnlessAllowed(t *testing.T) {
	t.Parallel()
	record, failed := settingsOn(t, false, fanouttest.Scale{})
	if failed != "" {
		t.Fatalf("Settings with the zero scale failed: %s", failed)
	}
	var longest time.Duration
	for name, setting := range each(record) {
		if setting < 30*time.Second {
			t.Errorf("the record setting %s is %v, below 30 seconds", name, setting)
		}
		longest = max(longest, setting)
	}
	if record.NotificationsAge < 11*time.Minute {
		t.Errorf("ENVOY_NOTIFICATIONS' record age is %v, below 11 minutes", record.NotificationsAge)
	}
	for name, setting := range map[string]time.Duration{"CopyTTL": record.CopyTTL, "RoleDeadline": record.RoleDeadline, "PositionKeep": record.PositionKeep} {
		if setting != record.NotificationsAge {
			t.Errorf("the record setting %s is %v, want ENVOY_NOTIFICATIONS' age %v", name, setting, record.NotificationsAge)
		}
	}
	if record.ReWake >= record.NotificationsAge {
		t.Errorf("the re-wake interval %v is not below ENVOY_NOTIFICATIONS' age %v", record.ReWake, record.NotificationsAge)
	}
	if record.Heartbeat >= record.PresenceAge {
		t.Errorf("the heartbeat interval %v is not below the presence age %v", record.Heartbeat, record.PresenceAge)
	}
	if got := record.Longest(); got != longest {
		t.Errorf("Longest() = %v, want the longest setting %v", got, longest)
	}

	if _, failed := settingsOn(t, false, fanouttest.Scaled(0.1)); failed == "" {
		t.Errorf("Settings took a non-zero scale where the scale is not allowed")
	}
	scaled, failed := settingsOn(t, true, fanouttest.Scaled(0.1))
	if failed != "" {
		t.Fatalf("Settings refused an allowed scale: %s", failed)
	}
	for name, setting := range each(scaled) {
		if want := time.Duration(float64(each(record)[name]) * 0.1); setting != want {
			t.Errorf("the scaled setting %s is %v, want a tenth of %v, %v", name, setting, each(record)[name], want)
		}
	}
}
