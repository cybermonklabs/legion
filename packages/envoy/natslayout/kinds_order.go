package natslayout

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/natsgrant"
)

// ChangingKinds are the kinds that a setting can name, in the order of the alphabet: each has an account
// of its own at the session step.
func ChangingKinds() []string { return changingKinds() }

// KindsBefore are the kinds that change over before kind does: the sessions before each listener and
// Dispatch, and the readers before the provisioning job. Every other kind has none.
func KindsBefore(kind string) []string {
	switch {
	case slices.Contains(senderKinds, kind):
		return []string{KindSession}
	case kind == natsgrant.KindTopology:
		return []string{natsgrant.KindJSRead}
	}
	return nil
}

// KindsAfter are the kinds that KindsBefore puts after kind, which go back before it does.
func KindsAfter(kind string) []string {
	switch kind {
	case KindSession:
		return slices.Clone(senderKinds)
	case natsgrant.KindJSRead:
		return []string{natsgrant.KindTopology}
	}
	return nil
}

// NativeNeeds reports whether a session on the native path needs kind in its own account: the sessions,
// each kind of listener and Dispatch.
func NativeNeeds(kind string) bool { return slices.Contains(nativeKinds, kind) }

// LastPlaced is the last moment from started to ended at which a program with the setting k gave a login
// of kind an account of its own, where own is true, or else the global one. ever is false where it gave
// none: a kind that left the account at a moment counts until then, and one that came back counts again.
func (k Kinds) LastPlaced(kind string, own bool, started, ended time.Time) (last time.Time, ever bool) {
	if k.At(ended).Has(kind) == own {
		return ended, true
	}
	if k.At(started).Has(kind) != own {
		return time.Time{}, false
	}
	return k.At(started).Until(kind), true
}
