package followers

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type sight struct {
	sees     string
	projects map[string]bool
	private  []string
	doubt    string
}

func (s sight) project(project string) bool {
	switch {
	case s.sees == native.FanoutSeesAll || s.projects[project]:
		return true
	case s.sees == native.FanoutSeesListed || s.doubt != "":
		return false
	}
	return !slices.Contains(s.private, project)
}

func (s sight) session(projects []string) bool {
	return len(projects) == 0 && s.sees != native.FanoutSeesListed || slices.ContainsFunc(projects, s.project)
}

func doubtOf(list visible.ListState) string {
	switch list {
	case visible.ListWhole:
		return ""
	case visible.ListPartial:
		return native.FanoutIncompletePrivateListUnsynced
	}
	return native.FanoutIncompletePrivateListUnreadable
}
