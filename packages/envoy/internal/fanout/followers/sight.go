package followers

import "slices"

type sight struct {
	sees     string
	projects map[string]bool
	private  map[string]bool
	doubt    string
}

func (s sight) project(project string) bool {
	switch {
	case s.sees == SeesAll || s.projects[project]:
		return true
	case s.sees == SeesListed || s.doubt != "":
		return false
	}
	return !s.private[project]
}

func (s sight) session(projects []string) bool {
	return len(projects) == 0 && s.sees != SeesListed || slices.ContainsFunc(projects, s.project)
}
