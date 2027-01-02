package model

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The error of an attempt whose copy no session took names how long the listener kept the copy: a
// whole number of hours in hours, any other whole number of minutes in minutes, in words up to
// thirteen. A keep time Dispatch does not know, zero, gives an error that names none, and so does a
// keep time that is no whole number of minutes, which the error does not round. The error of a
// forward not confirmed, of a mode the holder does not advertise, of a key another role's message
// holds and of a copy too large for the bus names no keep time, whatever the keep time. With the
// keep time taken away, every error of a copy no session took names one hour, and the rows of the
// other keep times fail.
func TestAKeptDeliverysFailureNamesTheCopysKeepTime(t *testing.T) {
	t.Parallel()
	const role = "legion-kept-planner"
	unknown := "The listener deferred the message. No live session was the holder of role:" + role + " before the message expired."
	keptFor := func(words string) string {
		return "The listener deferred the message for " + words + ", and no live session was the holder of role:" + role + " in that time."
	}
	unconfirmed := "The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause
	mode := "The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer."
	conflict := "The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id."
	tooLarge := "The listener deferred the message, and did not forward it to the holder of role:" + role + ": with the header that names where it was first published, the message is too large for the message bus."
	for _, row := range []struct {
		name    string
		keptFor time.Duration
		forward bool
		cause   string
		want    string
	}{
		{"the default hour, its notice naming no cause", time.Hour, false, "", keptFor("one hour")},
		{"the default hour, its notice naming expired", time.Hour, false, "expired", keptFor("one hour")},
		{"two hours", 2 * time.Hour, false, "expired", keptFor("two hours")},
		{"three hours", 3 * time.Hour, false, "expired", keptFor("three hours")},
		{"one minute", time.Minute, false, "expired", keptFor("one minute")},
		{"thirteen minutes", 13 * time.Minute, false, "expired", keptFor("thirteen minutes")},
		{"14 minutes", 14 * time.Minute, false, "expired", keptFor("14 minutes")},
		{"90 minutes", 90 * time.Minute, false, "expired", keptFor("90 minutes")},
		{"179 minutes", 179 * time.Minute, false, "expired", keptFor("179 minutes")},
		{"a keep time Dispatch does not know", 0, false, "expired", unknown},
		{"a keep time Dispatch does not know, its notice naming no cause", 0, false, "", unknown},
		{"a keep time below zero", -time.Hour, false, "expired", unknown},
		{"a keep time that is no whole number of minutes", 90 * time.Second, false, "expired", unknown},
		{"a cause Dispatch does not know, kept for two hours", 2 * time.Hour, false, "unknown", keptFor("two hours")},
		{"a cause Dispatch does not know, its keep time unknown", 0, false, "unknown", unknown},
		{"a forward not confirmed, kept for the default hour", time.Hour, true, "expired", unconfirmed},
		{"a forward not confirmed, kept for two hours", 2 * time.Hour, true, "expired", unconfirmed},
		{"a forward not confirmed, its keep time unknown", 0, true, "", unconfirmed},
		{"a mode the holder does not advertise, kept for the default hour", time.Hour, false, "delivery_mode", mode},
		{"a mode the holder does not advertise, kept for three hours", 3 * time.Hour, false, "delivery_mode", mode},
		{"a mode the holder does not advertise, its keep time unknown", 0, false, "delivery_mode", mode},
		{"a key another role's message holds, kept for the default hour", time.Hour, false, "key_conflict", conflict},
		{"a key another role's message holds, kept for 90 minutes", 90 * time.Minute, false, "key_conflict", conflict},
		{"a key another role's message holds, its keep time unknown", 0, false, "key_conflict", conflict},
		{"a copy too large for the bus, kept for the default hour", time.Hour, false, "too_large", tooLarge},
		{"a copy too large for the bus, kept for two hours", 2 * time.Hour, false, "too_large", tooLarge},
		{"a copy too large for the bus, its keep time unknown", 0, false, "too_large", tooLarge},
	} {
		if got := KeptDeliveryFailure(role, row.keptFor, row.forward, row.cause, "steer"); got != row.want {
			t.Errorf("%s: KeptDeliveryFailure = %q, want %q", row.name, got, row.want)
		}
	}
}
