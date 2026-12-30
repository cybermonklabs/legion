package model

import "time"

// ProjectControllerEventPayload is `project.controller_changed`: the session that holds a project's
// controller role moved. A null session names no holder.
type ProjectControllerEventPayload struct {
	PreviousSession *string   `json:"previous_session"`
	Session         *string   `json:"session"`
	WrittenAt       time.Time `json:"written_at"`
}

// ProjectCreatedEventType is the type of the event of a new project.
const ProjectCreatedEventType = "project.created"

// ProjectCreated binds project.created writers and readers to its payload type.
var ProjectCreated = declareEventPayload[ProjectCreatedPayload](ProjectCreatedEventType)

// ProjectUpdated binds project.updated writers and readers to its payload type.
var ProjectUpdated = declareEventPayload[ProjectUpdatedEventPayload]("project.updated")

// ProjectAccessChangedEventType is the type of the event of one change of a project's access.
const ProjectAccessChangedEventType = "project.access_changed"

// ProjectAccessChanged binds project.access_changed writers and readers to its payload type.
var ProjectAccessChanged = declareEventPayload[ProjectAccessEventPayload](ProjectAccessChangedEventType)

// ProjectControllerChanged binds project.controller_changed writers and readers to its payload type.
var ProjectControllerChanged = declareEventPayload[ProjectControllerEventPayload]("project.controller_changed")

// AccessGroupChangedEventType is the type of the event of one change of an access group.
const AccessGroupChangedEventType = "access_group.changed"

// AccessGroupChanged binds access_group.changed writers and readers to its payload type.
var AccessGroupChanged = declareEventPayload[AccessGroupEventPayload](AccessGroupChangedEventType)

// PriorityUpdatedEventType is the type of the event of one change of a priority.
const PriorityUpdatedEventType = "priority.updated"

// PriorityUpdated binds priority.updated writers and readers to its payload type.
var PriorityUpdated = declareEventPayload[PriorityEventPayload](PriorityUpdatedEventType)
