package delivery

import "slices"

// windowLabels is a pull request's labels as windowPullSelection reads them: one page, and whether
// GitHub holds more.
type windowLabels struct {
	Page struct {
		More bool `json:"hasNextPage"`
	} `json:"pageInfo"`
	Nodes []struct {
		Name string `json:"name"`
	} `json:"nodes"`
}

// names is the label names in order, none an empty list; nil where GitHub did not answer them or
// holds more than the page read, which leaves the facts' labels as they were.
func (l *windowLabels) names() []string {
	if l == nil || l.Page.More {
		return nil
	}
	names := make([]string, 0, len(l.Nodes))
	for _, node := range l.Nodes {
		names = append(names, node.Name)
	}
	slices.Sort(names)
	return names
}
