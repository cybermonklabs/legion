package rolelease

import "github.com/sjawhar/envoy/listenerwire/native"

// MaySee says whether a caller may see a copy: only if it sees every project that the copy names. One
// hidden project is enough for a No, whatever nobody can say about the others. A copy that could not
// be placed in a project is visible to nobody. What the copy asks of its reader's login counts by the
// projects that the caller's token names alone, also for a caller that sees every project.
func MaySee(m Mentions, by Caller, public Public) Answer {
	if !m.Placed || !m.Login.FulfilledBy(by.names) {
		return No
	}
	return every(m.Projects, func(project string) Answer { return by.Sees(project, public) })
}

// LiveSees says whether a holder that runs may see a copy.
func (h Held) LiveSees(m Mentions, public Public) Answer {
	if h.Holds != Yes || h.State != native.HolderLive {
		return No
	}
	return holderSees(m, *h.Holder, public)
}

func holderSees(m Mentions, h Holder, public Public) Answer {
	switch {
	case h.Sees.Known:
		return MaySee(m, Caller{Projects: h.Sees.Projects, Limited: h.Sees.Limited}, public)
	case !m.Placed:
		return No
	case m.Login != "":
		return Unknown
	}
	return Yes
}
