package model

import (
	"slices"
	"strings"
)

func (a Actor) person() string {
	switch {
	case a.Kind == "user":
		return CanonicalLogin(a.ID)
	case a.Owner != nil:
		return CanonicalLogin(*a.Owner)
	}
	return ""
}

// After is a, for a write that follows from writes of causes or holds words of theirs. Its CausedBy gains the person behind
// each of them: a user, the owner of a session, and the CausedBy of each. It never names the person behind a.
//
// CausedBy is logins, sorted and separated by commas. It is stored beside the actor, in events.caused_by, and is no part of
// the author that is shown.
func (a Actor) After(causes ...Actor) Actor {
	logins := strings.Split(a.CausedBy, ",")
	for _, cause := range causes {
		logins = append(logins, cause.person())
		logins = append(logins, strings.Split(cause.CausedBy, ",")...)
	}
	slices.Sort(logins)
	shown := a.person()
	logins = slices.DeleteFunc(slices.Compact(logins), func(login string) bool { return login == "" || login == shown })
	a.CausedBy = strings.Join(logins, ",")
	return a
}
