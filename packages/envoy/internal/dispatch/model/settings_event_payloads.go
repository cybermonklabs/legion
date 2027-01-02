package model

import "time"

// SpecSource is a repository whose approved spec a project holds, on the branch it is read from.
type SpecSource struct {
	Project   string    `json:"project"`
	Repo      string    `json:"repo"`
	Branch    string    `json:"branch"`
	Enabled   bool      `json:"enabled"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SpecSourceEventPayload is `settings.spec_source.updated`, which no write appends and the event log
// still holds.
type SpecSourceEventPayload struct {
	Source  SpecSource `json:"source"`
	Deleted bool       `json:"deleted"`
}

// ProjectDefaultAssigneeEventPayload is `settings.project_default_assignee.updated`: the person a
// project's unowned work now lands on. ThreadLogins are the people whose Inbox the change moves,
// which an event stored before the member existed leaves out.
type ProjectDefaultAssigneeEventPayload struct {
	Project      string   `json:"project"`
	Assignee     string   `json:"assignee"`
	ThreadLogins []string `json:"thread_logins"`
}

// RepoProjectMapping is the project a repository's work was filed under.
type RepoProjectMapping struct {
	Repo      string    `json:"repo"`
	Project   string    `json:"project"`
	Default   bool      `json:"default"`
	RenamedTo *string   `json:"renamed_to"`
	CreatedBy Actor     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// RepoProjectEventPayload is `settings.repo_project.updated`, which no write appends and the event log
// still holds.
type RepoProjectEventPayload struct {
	Mapping RepoProjectMapping `json:"mapping"`
	Deleted bool               `json:"deleted"`
}

// SpecSourceUpdated binds settings.spec_source.updated, which no server code writes, to its payload
// type, through which the stored rows are decoded.
var SpecSourceUpdated = declareEventPayload[SpecSourceEventPayload]("settings.spec_source.updated")

// ProjectDefaultAssigneeUpdated binds settings.project_default_assignee.updated writers and readers to
// its payload type.
var ProjectDefaultAssigneeUpdated = declareEventPayload[ProjectDefaultAssigneeEventPayload]("settings.project_default_assignee.updated")

// RepoProjectUpdated binds settings.repo_project.updated to its payload type. No server code writes
// this event any more, and its stored rows are decoded through this declaration.
var RepoProjectUpdated = declareEventPayload[RepoProjectEventPayload]("settings.repo_project.updated")
