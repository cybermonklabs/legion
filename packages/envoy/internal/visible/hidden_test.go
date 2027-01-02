package visible

import "testing"

func TestASessionIsHiddenWhereOnlyPrivateProjectsOfOthersNameIt(t *testing.T) {
	t.Parallel()
	whole := PrivateList{State: ListWhole, Projects: []string{"PRIV", "OWN"}}
	for name, row := range map[string]struct {
		projects       []string
		unknown        bool
		private        PrivateList
		hidden, unread bool
	}{
		"another's private project":                 {projects: []string{"PRIV"}, private: whole, hidden: true},
		"the caller's own private project":          {projects: []string{"OWN"}, private: whole},
		"its own beside another's":                  {projects: []string{"PRIV", "OWN"}, private: whole},
		"a public project beside another's private": {projects: []string{"PRIV", "PUB"}, private: whole},
		"a public project":                          {projects: []string{"PUB"}, private: whole},
		"no project":                                {private: whole},
		"no list was ever written":                  {projects: []string{"PRIV"}, private: PrivateList{State: ListAbsent}},
		"an unread list":                            {projects: []string{"PUB"}, unread: true},
		"a list without its key synced":             {projects: []string{"PUB"}, private: PrivateList{State: ListPartial, Projects: whole.Projects}, unread: true},
		"an unread list and the caller's project":   {projects: []string{"OWN"}},
		"an unread list and no project":             {},
		"unknown rights":                            {unknown: true, private: whole, hidden: true},
		"unknown rights and no private project":     {unknown: true, private: PrivateList{State: ListWhole}},
		"unknown rights and only the caller's own":  {unknown: true, private: PrivateList{State: ListWhole, Projects: []string{"OWN"}}},
		"unknown rights and an unread list":         {unknown: true, unread: true},
		"unknown rights that name the caller's own": {projects: []string{"OWN"}, unknown: true, private: whole, hidden: true},
	} {
		hidden, readable := HidesSession([]string{"OWN"}, row.projects, !row.unknown, func() PrivateList { return row.private })
		if hidden != row.hidden || readable == row.unread {
			t.Errorf("%s: hidden %t and readable %t, want %t and %t", name, hidden, readable, row.hidden, !row.unread)
		}
	}
}
