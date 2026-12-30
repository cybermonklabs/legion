package nativeclient

import "github.com/sjawhar/envoy/internal/sessionmailruns"

func thinFollows(session string, limits followLimits, s sessionmailruns.Saved, takenOff map[string]string, changes []followChange) *follows {
	return newFollows(session, limits, s.IsNew, followRecord{followed: thinSaved(s.List, takenOff, s.PathChangeSaved), wasAsked: s.ListWasAsked}, changes)
}
