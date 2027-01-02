package legion

// issue.go holds the one per-issue rule of what the Legion intake recorded (dispatch://INFRA-4869): how
// an issue's newest observations read as its phase, its slot, what it waits on and the claims of
// its roles (IssueState), and where the project's admission block puts it (AdmissionOf, and
// Admission's Place, Blockers and BlockersOf). Two readers take an issue through it: the Legion
// board, whose cards are every issue of the project (api/core/legion_board.go), and one issue's read,
// GET /api/v2/issues/{key}?include=legion, which reads that issue alone (ReadIssue). One rule stated twice
// is two rules, and a card that put an issue in one phase, or a role in a turn, while the issue's
// own answer said another would be two answers about the same issue a page draws side by side (the
// spec's R1: "the card and the answer agree on the phase, the roles in a turn and the slot").

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const claimWorking = "working"

// Label is the label that hands an issue's status to the Legion daemon. The daemon holds its own
// copy of the spelling (packages/daemon/internal/dispatch/types.go, LegionLabel): the two are
// separate constants in separate Go modules that have to be changed together, not one shared
// value. The close of stale pull requests reads it to find the Legion tree above an issue
// (prclose).
const Label = "legion"

// LabelSQL is the match of one label, named label in the statement that splices it, with Label in
// any ASCII case: lower(label) in the "C" collation, which folds only A-Z and so agrees with
// strings.EqualFold for this label. Every SQL answer to "Legion runs" reads this one match (api's
// walk up a chain and prclose's Legion ancestor), so no answer folds the case another way.
const LabelSQL = `lower(label collate "C") = '` + Label + `'`

// IssueState is one issue's newest observations, each taken through Observe: its phase and when
// the issue entered it, its slot, what it waits on, and every claim of its roles. The zero value is
// an issue nothing was observed of.
type IssueState struct {
	// Phase and PhaseSince are the newest phase observation and when the issue entered that phase,
	// as far as Dispatch saw: the moment the intake saw the phase take its value, or first saw it
	// (Newest.ChangedAt). Whether Dispatch saw the phase begin is IssueCurrent.PhaseStartSeen.
	// Phase is "" for a value that is not a string.
	Phase      string
	PhaseSince time.Time
	// Slot is the index of the admission slot the issue holds, nil while it holds none.
	Slot *int
	// WaitingOn is what a root in `awaiting_person` waits on, the daemon's object exactly as the
	// intake stored it, nil where the issue waits on nothing. It stays bytes: Dispatch records
	// the wait and does not model it, so a field a later daemon adds reaches every reader, and each
	// reader takes from it what it shows (the board's card takes three fields).
	WaitingOn json.RawMessage
	// claims is the state of each role's claim, by role: every role the daemon names a claim of,
	// whatever its state, a `retired` claim and a role Dispatch does not know included.
	claims map[string]string
	inTurn map[string]bool
}

// RoleClaim is one role with a claim on an issue, and where that claim is in its life (the
// daemon's supervise.ClaimState: `working`, `idle`, `retired`, or whatever a later daemon names).
type RoleClaim struct {
	Role   string `json:"role"`
	State  string `json:"state"`
	InTurn bool   `json:"in_turn"`
}

// Observe takes one newest observation into the issue, as legion_current holds it: the field, its
// value as JSON and when the field took that value (Newest.ChangedAt). A value that is not the
// shape the field is read as leaves the field as it stands: the daemon owns the wire shape, and a
// reader of one names what it expects rather than trusting it. A `null` is the intake's word for a
// field the newest good read no longer carries (recordObservations), so it clears the slot, the
// wait and a role's claim; a claim whose value is not a string names no state, and is no claim
// either. A field this does not name, such as the issue's `tree`, is not part of its state. The
// slot is decoded by the one decode of the field (ParseSlot). The wait keeps value's own bytes, so a
// caller hands value over and does not write to it again.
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
	case strings.HasPrefix(field, InTurnFieldPrefix):
		var inTurn *bool
		if err := json.Unmarshal(value, &inTurn); err != nil {
			return
		}
		role := strings.TrimPrefix(field, InTurnFieldPrefix)
		if inTurn == nil {
			delete(s.inTurn, role)
			return
		}
		if s.inTurn == nil {
			s.inTurn = map[string]bool{}
		}
		s.inTurn[role] = *inTurn
	}
}

func (s *IssueState) inTurnOf(role, state string) bool {
	return s.inTurn[role] || state == claimWorking
}

func (s *IssueState) Working() []string {
	working := []string{}
	for role, state := range s.claims {
		if s.inTurnOf(role, state) {
			working = append(working, role)
		}
	}
	slices.Sort(working)
	return working
}

// Roles is every claim of the issue with its state: the roles legionclaim.Roles names first, in
// that order, which is the order of the default steps and the one an issue's agents are listed in,
// then every other role by name, so a role a later daemon adds is shown after the ones Dispatch
// knows rather than dropped. It is never nil.
func (s *IssueState) Roles() []RoleClaim {
	roles := make([]RoleClaim, 0, len(s.claims))
	for _, role := range legionclaim.Roles {
		if state, held := s.claims[role]; held {
			roles = append(roles, RoleClaim{Role: role, State: state, InTurn: s.inTurnOf(role, state)})
		}
	}
	known := len(roles)
	for role, state := range s.claims {
		if !slices.Contains(legionclaim.Roles, role) {
			roles = append(roles, RoleClaim{Role: role, State: state, InTurn: s.inTurnOf(role, state)})
		}
	}
	slices.SortFunc(roles[known:], func(a, b RoleClaim) int { return strings.Compare(a.Role, b.Role) })
	return roles
}

// Place is where key stands in the daemon's waiting line: its index in Waiting plus one, so the
// first in the line is 1, and the line's length. ok is false, with both 0, where the line does not
// name key, and for a nil Admission, a project whose daemon recorded none. An issue the line names
// twice, which no daemon sends, stands where it is named first, as the board's Queue column shows
// it.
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

// AdmissionOf is the admission block a newest `admission` value holds, or nil where the value does
// not decode as one. The board and one issue's read both take the project's `admission` row
// through it (api/core/legion_board.go's observeProject, ReadIssue), so both read a value of another
// shape as no block: the daemon owns the wire shape, and a reader of one names what it expects
// rather than trusting it.
func AdmissionOf(value []byte) *Admission {
	var admission Admission
	if err := json.Unmarshal(value, &admission); err != nil {
		return nil
	}
	return &admission
}

// HoldReasonOf is the daemon's reason for keeping key from its waiting line.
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

const personOrControllerEventSQL = `(
	(actor->>'kind' = 'user' and actor->>'id' <> '')
	or payload->>'status_role' in ('person', 'controller')
)`

const statusStopReasonSQL = `case
	when payload->>'status_role' = 'controller' then 'The project''s controller stopped this child.'
	when ` + personOrControllerEventSQL + ` then 'A person stopped this child.'
	when actor->>'kind' = 'session' and actor->>'id' <> '' and actor->'proven' = 'true'::jsonb
		then 'Dispatch cannot verify the permission used to park this child.'
	else 'Dispatch cannot verify who parked this child.'
end`

const managingParentParkEventSQL = `(
	type = 'issue.updated' and payload->>'status' = 'backlog' and payload->'changed' ? 'status'
	and payload->>'status_role' = 'managing_parent'
	and actor->>'kind' = 'session' and actor->>'id' <> '' and actor->'proven' = 'true'::jsonb
)`

// RecordedStopReasonSQL reads the stop reason from an event that ends local work.
// The expression yields NULL for other events. It reads the child's own event log,
// including notices that Dispatch writes when an ancestor stops.
const RecordedStopReasonSQL = `case
	when type = '` + contracts.DispatchIssueStopped + `' then 'An ancestor stopped this child.'
	when type in ('issue.updated', 'issue.closed') and payload->>'legion_label_change' = 'removed'
		then 'The child''s Legion label was removed.'
	when type = 'issue.closed' and payload->'close'->>'disposition' = 'cancelled'
		then 'The child was closed as cancelled.'
	when type = 'issue.updated' and payload->>'status' = 'backlog'
		and payload->'status_rights' = 'true'::jsonb
		and not coalesce(payload->'changed' ? 'status', false)
		then case when ` + personOrControllerEventSQL + ` then ` + statusStopReasonSQL + `
			else 'Dispatch cannot verify the last stop.' end
end`

// ManagingParentParkNoticeSQL checks an event against the exact ancestor park that issued the notice.
// The actor and source role must agree, since a managing session can also write as a controller.
const ManagingParentParkNoticeSQL = `(
	event.type = '` + contracts.DispatchIssueStopped + `'
	and event.payload->>'cause' = '` + contracts.DispatchStopCauseBacklog + `'
	and event.actor->>'kind' = 'session' and event.actor->>'id' <> ''
	and event.actor->'proven' = 'true'::jsonb
	and exists (
		select from events source
		where source.issue_key = event.payload->>'by'
			and source.seq::text = event.payload->>'by_seq'
			and source.actor = event.actor
			and ` + managingParentParkEventSQL + `
	)
)`

// ChildStartHistory reports whether a child started and whether its history holds a pause.
// Todo history and recorded stops make a child ineligible for first admission.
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
		select from events where issue_key = $1 and (
			(`+RecordedStopReasonSQL+`) is not null
			or (type in ('issue.created', 'issue.updated') and payload->>'status' = 'todo')
		)
	)`, key, project, inFlight, FieldPhase, []string{PhaseAdmitted, PhaseHeld, PhaseUnrecorded}).Scan(&started, &paused)
	return started, paused, err
}

// UnclearedChildStop reads the newest stop the session cannot clear. An authorized Todo only
// clears stops in earlier events. A later park by an architect preserves other writers' stops.
func UnclearedChildStop(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key, session string, backlogStatuses []string) (string, error) {
	var reason string
	err := q.QueryRow(ctx, `with last_resume as (
		select seq from events where issue_key = $1 and type = 'issue.updated'
			and payload->>'status' = 'todo' and payload->'changed' ? 'status'
			and `+personOrControllerEventSQL+`
		order by seq desc limit 1
	), stops as (
		select seq, case when `+ManagingParentParkNoticeSQL+` then
			case when event.actor->>'id' <> $3 then 'Another session parked this child. The stop came from an ancestor.' end
		else coalesce((`+RecordedStopReasonSQL+`), case
			when type = 'issue.updated' and payload->'changed' ? 'status'
				and payload->>'status' = any($2)
				and (select previous.payload->>'status' from events previous
					where previous.issue_key = $1 and previous.seq < event.seq
						and previous.type in ('issue.created', 'issue.updated', 'issue.closed')
						and previous.payload ? 'status'
					order by previous.seq desc limit 1) <> all($2)
				then case when `+managingParentParkEventSQL+` then
					case when event.actor->>'id' <> $3 then 'Another session parked this child.' end
					else `+statusStopReasonSQL+` end
		end) end as reason
		from events event where issue_key = $1
			and seq >= coalesce((select seq from last_resume), 0)
	)
	select coalesce((select reason from stops where reason is not null order by seq desc limit 1), '')`,
		key, backlogStatuses, session).Scan(&reason)
	return reason, err
}

// Blockers is the issues `admission.blocked` names as holding each issue, by that issue, each list
// in the order the daemon stored it, never sorted, and nil for a nil Admission. It is the one rule
// of which entry names an issue's blockers: the map is filled in the block's stored order, so an
// issue two entries name, which no daemon sends, takes the last of them. The waiting line the
// board places its issues by reads the whole map once (NewWaitingLine), and BlockersOf reads one
// issue's list from it. Each list is the block's own; a caller reads it and does not change it.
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

// BlockersOf is the issues `admission.blocked` names as holding key, by Blockers' rule: in the
// order the daemon stored them, never sorted, and the last entry's list where two entries name
// key. It is an empty list, never nil, where no entry names key, where the entry's list is nil,
// and for a nil Admission, so an answer that carries it says [] rather than null. A list that is
// not empty is the block's own; a caller reads it and does not change it.
func (a *Admission) BlockersOf(key string) []string {
	if blockers := a.Blockers()[key]; blockers != nil {
		return blockers
	}
	return []string{}
}

// IssueCurrent is one issue's Legion state as Dispatch holds it (ReadIssue): whether the daemon
// records the issue, its newest observations, whether Dispatch saw its phase start, and the
// project's admission block, which places it in the waiting line and names what holds it.
type IssueCurrent struct {
	// Recorded is whether the daemon records the issue: its newest `phase` row holds a value. An
	// issue with no `phase` row was never in a state Dispatch recorded, which covers every issue of
	// a project whose daemon no read has answered, and one whose newest `phase` row is `null` left
	// the daemon's state (recordObservations writes every field of an issue gone from the state
	// `null`). A reader shows no state of an issue that is not recorded, whatever its other rows
	// hold.
	Recorded bool
	// State is the issue's newest observations, each taken through IssueState.Observe.
	State IssueState
	// PhaseStartSeen is whether Dispatch saw the issue enter the phase it is in: legion_observations
	// holds a `phase` row of the issue older than the newest one whose value is distinct from the
	// newest one's, a `null` counting as a value. Where it is false, the phase is the first value
	// Dispatch stored for the issue, so PhaseSince is when Dispatch first saw it there, not when it
	// started; after planning, `null`, planning, the current planning is not the first value
	// stored, so it is seen, and PhaseSince is when the issue came back (dispatch://INFRA-4869's
	// plan, decision 5). The intake never writes two equal rows in a row (recordObservations and
	// recordEvents), so "distinct" changes nothing for its rows; it keeps the answer right for rows
	// another writer left that break that rule. legion_current.changed_at cannot answer it: a
	// field's first row sets it as a change does, the moment Dispatch first saw the value.
	PhaseStartSeen bool
	// Admission is the project's admission block as the newest read recorded it, nil while no read
	// has recorded one: before the first read of a daemon, for a daemon that sends none, and for a
	// value of another shape, which the board reads as none too (AdmissionOf).
	Admission *Admission
}

// ReadIssue reads one issue's Legion state in one statement over legion_current: the issue's
// rows and the project's `admission` row, and nothing else of the project (not its `settings`
// row, and no other issue's rows). It takes ReadCurrent's null rule: a row whose newest value is
// `null` is a field the newest good read no longer carries, so it is observed as absent, and an
// issue whose newest `phase` row is `null` is not recorded (IssueCurrent.Recorded). Each field is
// observed at the moment it took its value (coalesce(changed_at, observed_at), as ReadCurrent
// reads it). The `phase` row's answer of IssueCurrent.PhaseStartSeen is a probe of the issue's own
// `phase` rows in legion_observations before the newest, through the index
// legion_observations_point (project, issue_key, field, observed_at), so it reads none of the
// history of any other field or issue.
//
// A caller that reads it beside another table of the intake does so in one repeatable-read
// transaction (Queryer), as the board reads ReadCurrent, so the answer is one moment's.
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

func daemonTokenSQL(alias string) string {
	return `regexp_replace(lower(` + alias + `.value->>'project'), '[^a-z0-9]', '', 'g')`
}

// ControllerProject reads which Dispatch project the controller of the Legion project token
// works for, the <project> of a controller's token (legion-<project>-controller), and whether
// Dispatch holds one (controllerProjectSQL).
func ControllerProject(ctx context.Context, db store.Queryer, token string) (project string, held bool, err error) {
	var named *string
	if err = db.QueryRow(ctx, `select `+controllerProjectSQL("$1::text"), token).Scan(&named); err != nil {
		return "", false, fmt.Errorf("read the project of the Legion project token %s: %w", token, err)
	}
	if named == nil {
		return "", false, nil
	}
	return *named, true, nil
}

// controllerProjectSQL is the key of the Dispatch project that the controller of the Legion project
// token in the SQL expression part works for, or null where Dispatch holds none. It is the one rule a
// workflow token's project part is held to (HeldRoleProjectSQL): the project whose Legion
// daemon (legion_settings) reports that token (daemonTokenSQL), and a project that names no daemon
// gets no project-part check, so where no daemon reports the token it is the project that names no
// daemon and whose key the token spells. A project whose daemon has reported no token, or another
// one, is no project of the token, whatever its key spells. Two projects of one token are a
// misconfiguration: one whose daemon reports it comes first, then the lowest key, so each read
// answers the same.
func controllerProjectSQL(part string) string {
	return `(select p.key from projects p
		left join legion_settings s on s.project = p.key
		left join legion_current st on st.project = s.project and st.issue_key = '` + AdmissionKey + `' and st.field = '` + FieldSettings + `'
		where case when s.project is null then p.key = ` + upperSQL(part) + ` else ` + daemonTokenSQL("st") + ` = ` + part + ` end
		order by s.project is null, p.key
		limit 1)`
}

// upperSQL upper-cases the SQL text expression text the same in every locale.
func upperSQL(text string) string {
	return `translate(` + text + `, 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')`
}

// lowerSQL lower-cases the SQL text expression text the same in every locale.
func lowerSQL(text string) string {
	return `translate(` + text + `, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

// claimTokenSQL is legionclaim.CutClaimToken in SQL: the workflow token in the SQL text expression token cut into its project
// part, its issue's project part, its issue's number and its role, as a text array, or null where token is no workflow token.
func claimTokenSQL(token string) string {
	return `(select cut.claim from regexp_match(` + token + `, '^legion-([a-z0-9]+)-([a-z][a-z0-9]*)-([0-9]+)-([a-z][a-z0-9-]{0,31})$') as cut(claim)
		where (cut.claim)[4] <> 'controller')`
}

// HeldRoleProject reads whether token is a Legion role that Dispatch holds, and the Dispatch project it is a role of
// (HeldRoleProjectSQL). A token that is no Legion role Dispatch holds reads as not held, with no project.
func HeldRoleProject(ctx context.Context, db store.Queryer, token string) (project string, held bool, err error) {
	var named *string
	if err = db.QueryRow(ctx, `select `+HeldRoleProjectSQL("$1::text"), token).Scan(&named); err != nil {
		return "", false, fmt.Errorf("read whether Dispatch holds the Legion role %s: %w", token, err)
	}
	if named == nil {
		return "", false, nil
	}
	return *named, true, nil
}

// HeldRoleProjectSQL is the key of the Dispatch project whose Legion role the token in the SQL text expression token is, or null
// where it is no Legion role that Dispatch holds. A project controller's token (legion-<project>-controller) is held where
// Dispatch holds a project its project part names, and is that project's (controllerProjectSQL). A workflow token
// (legion-<project>-<issue>-<role>) is its issue's project's, and is held where Dispatch holds that issue, where its project part
// is the token that the daemon of the issue's project reports if that project names a daemon (legion_settings, daemonTokenSQL),
// and where its role is one of Legion's six (legionclaim.Roles) or one the daemon recorded a claim of on the issue. The claim and
// the token are read only where the issue's Dispatch project (issues.project_key) names a daemon: the rows an earlier daemon left
// in legion_current are no daemon's state now, as one issue's own Legion read takes them (api/issues/legion_issue.go's
// readLegionIssue). Any other token is no Legion role. It is one statement, so every row it reads answers one moment.
func HeldRoleProjectSQL(token string) string {
	return `(select case
		when named.controller is not null then ` + controllerProjectSQL("named.controller") + `
		when named.claim is not null then (
			select ` + upperSQL("(named.claim)[2]") + ` from issues i
			left join legion_settings s on s.project = i.project_key
			left join legion_current c on c.project = s.project and c.issue_key = i.key and c.field = '` + ClaimFieldPrefix + `' || (named.claim)[4]
			left join legion_current st on st.project = s.project and st.issue_key = '` + AdmissionKey + `' and st.field = '` + FieldSettings + `'
			where i.key = ` + upperSQL("(named.claim)[2]") + ` || '-' || (named.claim)[3]
			  and (s.project is null or ` + daemonTokenSQL("st") + ` = (named.claim)[1])
			  and (c.field is not null or (named.claim)[4] = any(array['` + strings.Join(legionclaim.Roles, `', '`) + `'])))
		end
		from (select substring(` + token + ` from '^legion-([a-z0-9]+)-controller$') as controller, ` + claimTokenSQL(token) + ` as claim) named)`
}

// HeldRoleTokenSQL is the token in the SQL text expression token spelt with the key, in lower case, of the Dispatch project whose
// Legion role it is (HeldRoleProjectSQL): legion-<key>-<issue>-<role> for a role of an issue, and legion-<key>-controller for a
// project's controller. It is null where token is no Legion role that Dispatch holds.
func HeldRoleTokenSQL(token string) string {
	return `(select 'legion-' || ` + lowerSQL("held.project") + ` ||
			coalesce('-' || (held.claim)[2] || '-' || (held.claim)[3] || '-' || (held.claim)[4], '-controller')
		from (select ` + HeldRoleProjectSQL(token) + ` as project, ` + claimTokenSQL(token) + ` as claim) held
		where held.project is not null)`
}
