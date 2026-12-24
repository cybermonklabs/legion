package legion

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const claimWorking = "working"

const Label = "legion"

const LabelSQL = `lower(label collate "C") = '` + Label + `'`

type IssueState struct {
	Phase      string
	PhaseSince time.Time
	Slot       *int
	WaitingOn  json.RawMessage
	claims     map[string]string
}

type RoleClaim struct {
	Role  string `json:"role"`
	State string `json:"state"`
}

func (s *IssueState) Observe(field string, value []byte, at time.Time) {
	switch {
	case field == FieldPhase:
		s.Phase, s.PhaseSince = JSONString(value), at
	case field == FieldSlot:
		if slot, read := ParseSlot(value); read {
			s.Slot = slot
		}
	case field == FieldWaitingOn:
		switch trimmed := bytes.TrimSpace(value); {
		case string(trimmed) == "null":
			s.WaitingOn = nil
		case len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed):
			s.WaitingOn = json.RawMessage(trimmed)
		}
	case strings.HasPrefix(field, ClaimFieldPrefix):
		role, state := strings.TrimPrefix(field, ClaimFieldPrefix), JSONString(value)
		if state == "" {
			delete(s.claims, role)
			return
		}
		if s.claims == nil {
			s.claims = map[string]string{}
		}
		s.claims[role] = state
	}
}

func (s *IssueState) Working() []string {
	working := []string{}
	for role, state := range s.claims {
		if state == claimWorking {
			working = append(working, role)
		}
	}
	slices.Sort(working)
	return working
}

func (s *IssueState) Roles() []RoleClaim {
	roles := make([]RoleClaim, 0, len(s.claims))
	for _, role := range legionclaim.Roles {
		if state, held := s.claims[role]; held {
			roles = append(roles, RoleClaim{Role: role, State: state})
		}
	}
	known := len(roles)
	for role, state := range s.claims {
		if !slices.Contains(legionclaim.Roles, role) {
			roles = append(roles, RoleClaim{Role: role, State: state})
		}
	}
	slices.SortFunc(roles[known:], func(a, b RoleClaim) int { return strings.Compare(a.Role, b.Role) })
	return roles
}

func (a *Admission) Place(key string) (place, length int, ok bool) {
	if a == nil {
		return 0, 0, false
	}
	index := slices.Index(a.Waiting, key)
	if index < 0 {
		return 0, 0, false
	}
	return index + 1, len(a.Waiting), true
}

func AdmissionOf(value []byte) *Admission {
	var admission Admission
	if err := json.Unmarshal(value, &admission); err != nil {
		return nil
	}
	return &admission
}

func (a *Admission) HoldReasonOf(key string) string {
	if a != nil {
		for _, hold := range a.Held {
			if hold.Issue == key {
				return hold.Reason
			}
		}
	}
	return ""
}

func ChildStartHistory(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, project, key string, inFlight []string) (started, paused bool, err error) {
	err = q.QueryRow(ctx, `select exists (
		select from events where issue_key = $1 and type in ('issue.created', 'issue.updated', 'issue.closed')
		and (payload->>'status' = any($3) or payload->>'status' = 'done')
	) or exists (
		select from legion_observations where project = $2 and issue_key = $1 and field = $4
		and value <> 'null'::jsonb and (value #>> '{}') <> all($5::text[])
	), exists (
		select from events where issue_key = $1 and type = 'issue.updated'
		and payload->'changed' @> '"status"'::jsonb and payload->>'status' in ('triage', 'backlog', 'icebox')
	)`, key, project, inFlight, FieldPhase, []string{PhaseAdmitted, PhaseHeld, PhaseUnrecorded}).Scan(&started, &paused)
	return started, paused, err
}

func (a *Admission) Blockers() map[string][]string {
	if a == nil {
		return nil
	}
	blockers := make(map[string][]string, len(a.Blocked))
	for _, blocked := range a.Blocked {
		blockers[blocked.Issue] = blocked.BlockedBy
	}
	return blockers
}

func (a *Admission) BlockersOf(key string) []string {
	if blockers := a.Blockers()[key]; blockers != nil {
		return blockers
	}
	return []string{}
}

type IssueCurrent struct {
	Recorded       bool
	State          IssueState
	PhaseStartSeen bool
	Admission      *Admission
}

func ReadIssue(ctx context.Context, db Queryer, project, key string) (IssueCurrent, error) {
	rows, err := db.Query(ctx, `
		select newest.issue_key, newest.field, newest.value,
			coalesce(newest.changed_at, newest.observed_at),
			case when newest.field = $3 then exists (
				select 1
				from legion_observations older
				where older.project = newest.project and older.issue_key = newest.issue_key
					and older.field = newest.field and older.observed_at < newest.observed_at
					and older.value is distinct from newest.value
			) else false end
		from legion_current newest
		where newest.project = $1 and newest.value <> 'null'::jsonb
			and (newest.issue_key = $2 or (newest.issue_key = $4 and newest.field = $5))
	`, project, key, FieldPhase, AdmissionKey, FieldAdmission)
	if err != nil {
		return IssueCurrent{}, fmt.Errorf("read the Legion state of %s: %w", key, err)
	}
	defer rows.Close()
	var current IssueCurrent
	for rows.Next() {
		var issueKey, field string
		var value []byte
		var changedAt time.Time
		var startSeen bool
		if err := rows.Scan(&issueKey, &field, &value, &changedAt, &startSeen); err != nil {
			return IssueCurrent{}, fmt.Errorf("scan a Legion observation of %s: %w", key, err)
		}
		if issueKey == AdmissionKey && field == FieldAdmission {
			current.Admission = AdmissionOf(value)
			continue
		}
		if field == FieldPhase {
			current.Recorded, current.PhaseStartSeen = true, startSeen
		}
		current.State.Observe(field, value, changedAt)
	}
	if err := rows.Err(); err != nil {
		return IssueCurrent{}, fmt.Errorf("read the Legion state of %s: %w", key, err)
	}
	return current, nil
}
