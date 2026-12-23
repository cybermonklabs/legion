package delivery

import "slices"

type windowLabels struct {
	PageInfo windowPage    `json:"pageInfo"`
	Nodes    []githubLabel `json:"nodes"`
}

func (l *windowLabels) names() []string {
	if l == nil || l.PageInfo.HasNextPage {
		return nil
	}
	names := labelNames(l.Nodes)
	slices.Sort(names)
	return names
}
