package rolelease

import "github.com/sjawhar/envoy/listenerwire/native"

// MaySee says whether a caller may see a copy: only if it sees every project that the copy names. One
// hidden project is enough for a No, whatever nobody can say about the others. A copy that could not
// be placed in a project is visible to nobody.
func MaySee(c CopyRecord, by Caller, public Public) Answer {
	if !c.Placed {
		return No
	}
	return every(c.Projects, func(project string) Answer { return by.Sees(project, public) })
}

func holderSees(c CopyRecord, h Holder, public Public) Answer {
	if c.Placed && !h.Sees.Known {
		return Yes
	}
	return MaySee(c, Caller{Projects: h.Sees.Projects}, public)
}

func markSees(c CopyRecord, listed native.Visibility, public Public) Answer {
	return MaySee(c, Caller{Projects: listed.Projects}, func(project string) Answer {
		answer := public(project)
		if answer == No && !listed.Known {
			return Unknown
		}
		return answer
	})
}
