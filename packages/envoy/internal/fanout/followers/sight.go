package followers

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type sight struct {
	sees     string
	projects map[string]bool
	private  map[string]bool
	doubt    string
}

func (s sight) project(project string) bool {
	switch {
	case s.sees == native.FanoutSeesAll || s.projects[project]:
		return true
	case s.sees == native.FanoutSeesListed || s.doubt != "":
		return false
	}
	return !s.private[project]
}

func (s sight) session(projects []string) bool {
	return len(projects) == 0 && s.sees != native.FanoutSeesListed || slices.ContainsFunc(projects, s.project)
}
