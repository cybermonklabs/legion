package nativeclient

import "github.com/sjawhar/envoy/internal/sessionmailruns"

func thinFollows(_ string, limits followLimits, s sessionmailruns.Saved, takenOff map[string]string, changes []followChange) *follows {
	saved := thinSaved(s.List, takenOff, s.PathChangeSaved)
	saved.wasAsked = s.ListWasAsked
	return newFollows(limits, s.IsNew, saved, changes)
}
