package visible

import "slices"

// HidesSession is the rule by which a caller whose rights name allowed hears nothing of a session: each project that the
// session's own rights name is private, and allowed holds none of them. Where known is false, nobody can tell which
// projects the session's rights name, so it is hidden while there is any private project outside allowed.
//
// private is asked only where the answer turns on it. Where readable is false, its list could not be read, and nobody can
// tell whether the session is hidden.
func HidesSession(allowed, projects []string, known bool, private func() PrivateList) (hidden, readable bool) {
	may := func(project string) bool { return slices.Contains(allowed, project) }
	if known && (len(projects) == 0 || slices.ContainsFunc(projects, may)) {
		return false, true
	}
	listed, readable := private().read()
	if !readable {
		return false, false
	}
	if !known {
		return slices.ContainsFunc(listed, func(project string) bool { return !may(project) }), true
	}
	return !slices.ContainsFunc(projects, func(project string) bool { return !slices.Contains(listed, project) }), true
}
