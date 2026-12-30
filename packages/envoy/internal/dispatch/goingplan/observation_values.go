package goingplan

import "encoding/json"

type shownAdvances struct {
	IDs      []string `json:"ids"`
	Revision int64    `json:"revision"`
}

type issueProjection struct {
	Advances         *shownAdvances   `json:"advances,omitempty"`
	Assignee         **string         `json:"assignee,omitempty"`
	BlockedBy        *[]string        `json:"blocked_by,omitempty"`
	Components       *json.RawMessage `json:"components,omitempty"`
	DueDate          **string         `json:"due_date,omitempty"`
	ExternalLinks    *[]externalLink  `json:"external_links,omitempty"`
	Key              *string          `json:"key,omitempty"`
	Labels           *[]string        `json:"labels,omitempty"`
	Parent           **string         `json:"parent,omitempty"`
	Priority         **int            `json:"priority,omitempty"`
	PriorityFrom     **string         `json:"priority_from,omitempty"`
	Rank             *string          `json:"rank,omitempty"`
	Repo             **string         `json:"repo,omitempty"`
	ResolvedPriority **int            `json:"resolved_priority,omitempty"`
	Route            **string         `json:"route,omitempty"`
	Status           *string          `json:"status,omitempty"`
	Title            *string          `json:"title,omitempty"`
}

func issueValues(issue *issueSnapshot, fields []string) issueProjection {
	var values issueProjection
	for _, field := range fields {
		switch field {
		case "title":
			values.Title = &issue.Title
		case "status":
			values.Status = &issue.Status
		case "priority":
			values.Priority = &issue.Priority
			values.ResolvedPriority = &issue.ResolvedPriority
			values.PriorityFrom = &issue.PriorityFrom
		case "labels":
			values.Labels = &issue.Labels
		case "assignee":
			values.Assignee = &issue.Assignee
		case "route":
			values.Route = &issue.Route
		case "parent":
			values.Parent = &issue.Parent
		case "blocked_by":
			values.BlockedBy = &issue.BlockedBy
		case "components":
			values.Components = &issue.Components
		case "repo":
			values.Repo = &issue.Repo
		case "due_date":
			values.DueDate = &issue.DueDate
		case "external_links":
			values.ExternalLinks = &issue.ExternalLinks
		case "rank":
			values.Rank = &issue.Rank
		case "advances":
			ids := make([]string, 0, len(issue.Advances))
			for _, advance := range issue.Advances {
				if !advance.Inherited {
					ids = append(ids, advance.ID)
				}
			}
			values.Advances = &shownAdvances{IDs: ids, Revision: issue.AdvancesRevision}
		}
	}
	return values
}
