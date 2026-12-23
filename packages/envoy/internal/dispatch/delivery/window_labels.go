package delivery

import "slices"

// windowLabels is a pull request's labels as windowPullSelection reads them: one page, and whether
// GitHub holds more.
type windowLabels struct {
	PageInfo windowPage    `json:"pageInfo"`
	Nodes    []githubLabel `json:"nodes"`
}

// names is the label names in order, none an empty list; nil where GitHub did not answer them or
// holds more than the page read, which leaves the facts' labels as they were.
func (l *windowLabels) names() []string {
	if l == nil || l.PageInfo.HasNextPage {
		return nil
	}
	names := labelNames(l.Nodes)
	slices.Sort(names)
	return names
}
