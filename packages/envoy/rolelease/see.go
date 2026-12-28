package rolelease

import "github.com/sjawhar/envoy/listenerwire/native"

// MaySee says whether a caller may see a copy: only if it sees every project that the copy names. One
// hidden project is enough for a No, whatever nobody can say about the others. A copy that could not
// be placed in a project is visible to nobody.
func MaySee(m Mentions, by Caller, public Public) Answer {
	if !m.Placed {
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

// Wakes says whether a copy is a reason to tell somebody that mail waits for the role. It is one while nobody
// can say whether the holder may see it, since the wait would else end unnoticed.
func (h Held) Wakes(m Mentions, public Public) bool {
	return m.Placed && (h.Holder == nil || holderSees(m, *h.Holder, public) != No)
}

func holderSees(m Mentions, h Holder, public Public) Answer {
	if m.Placed && !h.Sees.Known {
		return Yes
	}
	return MaySee(m, Caller{Projects: h.Sees.Projects}, public)
}
