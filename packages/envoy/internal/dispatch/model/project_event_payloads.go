package model

import "time"

// ProjectControllerEventPayload is `project.controller_changed`: the session that holds a project's
// controller role moved. A null session names no holder.
type ProjectControllerEventPayload struct {
	PreviousSession *string   `json:"previous_session"`
	Session         *string   `json:"session"`
	WrittenAt       time.Time `json:"written_at"`
}

// ProjectCreated binds project.created writers and readers to its payload type.
var ProjectCreated = declareEventPayload[ProjectCreatedPayload]("project.created")

// ProjectUpdated binds project.updated writers and readers to its payload type.
var ProjectUpdated = declareEventPayload[ProjectUpdatedEventPayload]("project.updated")

// ProjectAccessChanged binds project.access_changed writers and readers to its payload type.
var ProjectAccessChanged = declareEventPayload[ProjectAccessEventPayload]("project.access_changed")

// ProjectControllerChanged binds project.controller_changed writers and readers to its payload type.
var ProjectControllerChanged = declareEventPayload[ProjectControllerEventPayload]("project.controller_changed")

// AccessGroupChanged binds access_group.changed writers and readers to its payload type.
var AccessGroupChanged = declareEventPayload[AccessGroupEventPayload]("access_group.changed")

// PriorityUpdated binds priority.updated writers and readers to its payload type.
var PriorityUpdated = declareEventPayload[PriorityEventPayload]("priority.updated")
