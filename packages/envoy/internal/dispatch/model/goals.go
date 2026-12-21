package model

import "time"

type GoalHolder struct {
	Kind      string  `json:"kind" enum:"session,architect_role"`
	SessionID *string `json:"session_id"`
}

type GoalSpec struct {
	Link    string `json:"link"`
	Version *int   `json:"version"`
}

type GoalObjective struct {
	Title    string   `json:"title"`
	Spec     GoalSpec `json:"spec"`
	PlanLink string   `json:"plan_link"`
}

type Goal struct {
	ID        string        `json:"goal_id"`
	Issue     string        `json:"issue"`
	Holder    GoalHolder    `json:"holder"`
	StartedBy Actor         `json:"started_by"`
	StartedAt time.Time     `json:"started_at"`
	EndedAt   *time.Time    `json:"ended_at"`
	EndReason *string       `json:"end_reason"`
	Objective GoalObjective `json:"objective"`
}

type GoalEvent struct {
	ID    string    `json:"goal_id"`
	Issue string    `json:"issue"`
	At    time.Time `json:"at"`
}

type GoalStarted struct {
	GoalEvent
	Holder    GoalHolder    `json:"holder"`
	Objective GoalObjective `json:"objective"`
}

type GoalMoved struct {
	GoalEvent
	From GoalHolder `json:"from"`
	To   GoalHolder `json:"to"`
}

type GoalEnded struct {
	GoalEvent
	EndReason   string   `json:"end_reason"`
	OpenItemIDs []string `json:"open_item_ids"`
}

type GoalStopped struct {
	GoalEvent
	StoppedBy   Actor    `json:"stopped_by"`
	OpenItemIDs []string `json:"open_item_ids"`
}

type GoalLocalEnd struct {
	GoalID     string    `json:"goal_id"`
	SessionID  string    `json:"session_id"`
	Kind       string    `json:"kind" enum:"complete,drop"`
	HostGoalID string    `json:"host_goal_id"`
	RecordedAt time.Time `json:"recorded_at"`
}
