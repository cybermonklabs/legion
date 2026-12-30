package model

const (
	// ProjectCreatedEventType is the type of the event of a new project.
	ProjectCreatedEventType = "project.created"
	// ProjectAccessChangedEventType is the type of the event of one change of a project's access.
	ProjectAccessChangedEventType = "project.access_changed"
	// AccessGroupChangedEventType is the type of the event of one change of an access group.
	AccessGroupChangedEventType = "access_group.changed"
	// PriorityUpdatedEventType is the type of the event of one change of a priority.
	PriorityUpdatedEventType = "priority.updated"
	// UserAgentStateUpdatedEventType is the type of the event of a person's mark on an agent.
	UserAgentStateUpdatedEventType = "user_agent_state.updated"
)
