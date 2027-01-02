package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ActivityExperimentHours is what events.activity_experiment_hours_public gives for one experiment:
// DataFromMs, from when the store's span rows are complete, DataToMs, through when they hold every
// span that arrived, each in milliseconds of the Unix epoch and nil when the store gives none,
// ExperimentVisible when every issue of the experiment's runs stands in a public project of the
// viewer's, and the hour rows of the sessions it shows.
type ActivityExperimentHours struct {
	DataFromMs        *int64
	DataToMs          *int64
	ExperimentVisible bool
	Rows              []ActivityExperimentHour
}

// ActivityExperimentHour is one hour of one span session of an experiment: the session's host and
// ID, the role of its issue worker, its agent name (empty for a root session), the session that
// started it (empty for a root session or when the store does not know it), the root session of its
// tree (the session itself for a root session, empty when the store does not know it), the hour's
// start, and the pieces of the hour, each time in milliseconds of the Unix epoch.
type ActivityExperimentHour struct {
	Host          string
	SessionID     string
	WorkerRole    string
	AgentName     string
	ParentSession string
	RootSession   string
	HourMs        int64
	Runs          []ActivityRun
	Actions       []ActivityAction
	Costs         []ActivityCost
}

// ActivityRun is the piece of one run of a state inside an hour.
type ActivityRun struct {
	State   string
	StartMs int64
	EndMs   int64
}

// ActivityAction is the piece of one tool call of a class inside an hour; Begins when the call
// starts in it.
type ActivityAction struct {
	Class   string
	StartMs int64
	EndMs   int64
	Begins  bool
}

// ActivityCost is one model call: when it started, its priced cost in US dollars, and Unpriced when
// it has no price.
type ActivityCost struct {
	AtMs     int64
	USD      float64
	Unpriced bool
}

var experimentID = regexp.MustCompile(`^[a-z][a-z0-9-]{1,29}$`)

type flag bool

func (f *flag) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "true", "1":
		*f = true
	case "false", "0":
		*f = false
	default:
		return fmt.Errorf("%s is no Bool", data)
	}
	return nil
}

type tuple []json.RawMessage

func (t tuple) decode(into ...any) error {
	if len(t) != len(into) {
		return fmt.Errorf("a tuple of %d members, want %d", len(t), len(into))
	}
	for i, member := range t {
		if err := json.Unmarshal(member, into[i]); err != nil {
			return err
		}
	}
	return nil
}

// ActivityExperimentHours reads events.activity_experiment_hours_public for experiment, an
// experiment ID, and issues, each an issue key of the scope's project that carries the
// experiment's label: the hour rows of the sessions the store ties to the experiment or to one of
// the issues, whose hour starts from the hour that holds since to before until, the times the span
// rows cover, and whether every issue of the experiment's runs stands in a public project of the
// viewer's. The view shows a session of the experiment only when every issue of its runs stands in
// a project of scope.Visible, so the read passes those projects.
func (r *Reader) ActivityExperimentHours(ctx context.Context, scope Scope, experiment string, issues []string, since, until time.Time) (ActivityExperimentHours, error) {
	if !experimentID.MatchString(experiment) {
		return ActivityExperimentHours{}, fmt.Errorf("read the event store: %q is not an experiment ID", experiment)
	}
	if len(issues) == 0 {
		return ActivityExperimentHours{}, fmt.Errorf("read the event store: experiment %s names no issue", experiment)
	}
	if _, err := scopeIssuesClause(scope, issues); err != nil {
		return ActivityExperimentHours{}, err
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = quote(issue)
	}
	projects := make([]string, len(scope.Visible))
	for i, project := range scope.Visible {
		projects[i] = quote(project)
	}
	type row struct {
		Host       string  `json:"host"`
		SessionID  string  `json:"session_id"`
		WorkerRole string  `json:"worker_role"`
		AgentName  string  `json:"agent_name"`
		Parent     string  `json:"parent_session"`
		Root       string  `json:"root_session"`
		HourMs     int64   `json:"hour_ms"`
		Runs       []tuple `json:"runs"`
		Actions    []tuple `json:"actions"`
		Costs      []tuple `json:"costs"`
		DataFromMs *int64  `json:"data_from_ms"`
		DataToMs   *int64  `json:"data_to_ms"`
		Visible    flag    `json:"experiment_visible"`
	}
	view := "events.activity_experiment_hours_public"
	rows, err := query[row](ctx, r, view,
		"SELECT host, session_id, worker_role, agent_name, parent_session, root_session, hour_ms, runs, actions, costs, data_from_ms, data_to_ms, experiment_visible\nFROM "+
			view+"(experiment = "+quote(experiment)+", issues = ["+strings.Join(keys, ", ")+"], projects = ["+strings.Join(projects, ", ")+
			"], since = "+quote(storeTime(since))+
			", until = "+quote(storeTime(until))+")\nORDER BY session_id, host, hour_ms")
	if err != nil {
		return ActivityExperimentHours{}, err
	}
	out := ActivityExperimentHours{}
	marked := false
	for _, row := range rows {
		if row.SessionID == "" {
			if marked {
				return ActivityExperimentHours{}, fmt.Errorf("read %s: two rows with no session", view)
			}
			marked = true
			out.DataFromMs, out.DataToMs, out.ExperimentVisible = row.DataFromMs, row.DataToMs, bool(row.Visible)
			continue
		}
		hour := ActivityExperimentHour{Host: row.Host, SessionID: row.SessionID, WorkerRole: row.WorkerRole,
			AgentName: row.AgentName, ParentSession: row.Parent, RootSession: row.Root, HourMs: row.HourMs}
		for _, t := range row.Runs {
			var run ActivityRun
			if err := t.decode(&run.State, &run.StartMs, &run.EndMs); err != nil {
				return ActivityExperimentHours{}, fmt.Errorf("read %s: a run of session %s: %w", view, row.SessionID, err)
			}
			hour.Runs = append(hour.Runs, run)
		}
		for _, t := range row.Actions {
			var action ActivityAction
			var begins uint8
			if err := t.decode(&action.Class, &action.StartMs, &action.EndMs, &begins); err != nil {
				return ActivityExperimentHours{}, fmt.Errorf("read %s: a tool call of session %s: %w", view, row.SessionID, err)
			}
			action.Begins = begins != 0
			hour.Actions = append(hour.Actions, action)
		}
		for _, t := range row.Costs {
			var cost ActivityCost
			var unpriced uint8
			if err := t.decode(&cost.AtMs, &cost.USD, &unpriced); err != nil {
				return ActivityExperimentHours{}, fmt.Errorf("read %s: a model call of session %s: %w", view, row.SessionID, err)
			}
			cost.Unpriced = unpriced != 0
			hour.Costs = append(hour.Costs, cost)
		}
		out.Rows = append(out.Rows, hour)
	}
	if !marked {
		return ActivityExperimentHours{}, fmt.Errorf("read %s: no row gives the times the span rows cover", view)
	}
	return out, nil
}
