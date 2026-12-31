package model

import (
	"encoding/json"
	"time"
)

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

// ProjectUpdated binds project.updated writers and readers to its payload type. Earlier builds stored
// the word of a project setting, since retired, under rank_order, the name that the order has now: a
// payload that holds a string there has no order.
var ProjectUpdated = declareEventPayloadRead("project.updated", readProjectUpdatedEventPayload)

func readProjectUpdatedEventPayload(raw []byte) (payload ProjectUpdatedEventPayload, err error) {
	stored := struct {
		*ProjectUpdatedEventPayload
		RankOrder json.RawMessage `json:"rank_order"`
	}{ProjectUpdatedEventPayload: &payload}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return payload, err
	}
	if order := stored.RankOrder; len(order) > 0 && order[0] != '"' {
		err = json.Unmarshal(order, &payload.RankOrder)
	}
	return payload, err
}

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
