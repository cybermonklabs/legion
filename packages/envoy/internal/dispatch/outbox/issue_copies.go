package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/eventmask"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// issueCopyScope holds each event's references and the projects their rows belong to.
// The pass adds these projects to its existing session-sight read.
// An all-public pass with no limited member creates no scope.
// A pass also needs no scope if every payload reads, names no reference and holds no advances entry.
type issueCopyScope struct {
	// reads holds each decoded payload by event id.
	// unread holds payload errors by event id. The fallback pass retries only that event's copies.
	reads                   map[int64]eventmask.IssuePayload
	unread                  map[int64]error
	issues, asks, artifacts []string
	askIDs, artifactIDs     []string
	askOf, artifactOf       map[string]string
	projects                []string
}

// issueCopyProjects reads the project of each named row, not the spelling of its key.
// Conversation files have no project. Their policy can read any session's project history,
// so only a pass naming such a file includes every project in its session-sight read.
const issueCopyProjects = `
	with targets as materialized (
		select project_key from issues where key = any($1::text[])
		union all
		select coalesce(i.project_key, ar.project_key) from asks a
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where a.id = any($2::text[]::uuid[])
		union all
		select coalesce(i.project_key, ar.project_key) from artifacts ar
		left join issues i on i.key = ar.issue_key
		where ar.id = any($3::text[]::uuid[])
	)
	select project_key from targets where project_key is not null
	union
	select key from projects where exists (select 1 from targets where project_key is null)
	order by 1`

// loadIssueCopyScope reads each event's references once through eventmask.ReadIssues.
// It then reads their projects in one statement (issueCopyProjects).
// Payload errors stay in unread for the caller to handle.
// It returns nil if every payload reads, names no reference and holds no advances entry.
func loadIssueCopyScope(ctx context.Context, deps Deps, events []envelopeEvent) (*issueCopyScope, error) {
	scope := &issueCopyScope{reads: map[int64]eventmask.IssuePayload{}}
	hasAdvances := false
	for _, event := range events {
		if _, read := scope.reads[event.ID]; read {
			continue
		}
		read, err := eventmask.ReadIssues(event.Type, event.Payload)
		if err != nil {
			if scope.unread == nil {
				scope.unread = map[int64]error{}
			}
			scope.unread[event.ID] = fmt.Errorf("read the references of event %d: %w", event.ID, err)
			continue
		}
		scope.reads[event.ID] = read
		scope.issues = append(scope.issues, read.Issues...)
		scope.asks = append(scope.asks, read.Asks...)
		scope.artifacts = append(scope.artifacts, read.Artifacts...)
		hasAdvances = hasAdvances || read.HasAdvances
	}
	if len(scope.issues)+len(scope.asks)+len(scope.artifacts) == 0 {
		if hasAdvances || len(scope.unread) > 0 {
			return scope, nil
		}
		return nil, nil
	}
	scope.issues = slices.Compact(slices.Sorted(slices.Values(scope.issues)))
	scope.asks = slices.Compact(slices.Sorted(slices.Values(scope.asks)))
	scope.artifacts = slices.Compact(slices.Sorted(slices.Values(scope.artifacts)))
	scope.askIDs, scope.askOf = validCopyUUIDs(scope.asks)
	scope.artifactIDs, scope.artifactOf = validCopyUUIDs(scope.artifacts)
	if err := deps.lanes.statement(func() error {
		rows, err := deps.Store.Pool.Query(ctx, issueCopyProjects, scope.issues, scope.askIDs, scope.artifactIDs)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var project string
			if err := rows.Scan(&project); err != nil {
				return err
			}
			scope.projects = append(scope.projects, project)
		}
		return rows.Err()
	}); err != nil {
		return nil, fmt.Errorf("read the projects an event's references name: %w", err)
	}
	return scope, nil
}

// loadCopyScopeOf reads one copy's scope for a holder check or an expiry keep.
// Unlike a fallback pass, these callers return a payload error at once.
func loadCopyScopeOf(ctx context.Context, deps Deps, item contracts.Envelope) (*issueCopyScope, error) {
	event, ok := readEnvelopeEvent(item)
	if !ok {
		return nil, nil
	}
	scope, err := loadIssueCopyScope(ctx, deps, []envelopeEvent{event})
	if err == nil && scope != nil {
		err = scope.unread[event.ID]
	}
	return scope, err
}

func validCopyUUIDs(ids []string) ([]string, map[string]string) {
	if len(ids) == 0 {
		return nil, nil
	}
	valid := make([]string, 0, len(ids))
	of := make(map[string]string, len(ids))
	for _, id := range ids {
		if parsed, err := uuid.Parse(id); err == nil {
			canonical := parsed.String()
			valid = append(valid, canonical)
			of[id] = canonical
		}
	}
	return valid, of
}

// needsReferenceSight reports whether read names a reference or holds an advances entry.
func needsReferenceSight(read eventmask.IssuePayload) bool {
	return len(read.Issues)+len(read.Asks)+len(read.Artifacts) > 0 || read.HasAdvances
}

// copyEventID reads the event id that envelope puts in SourceEventID.
// It returns 0, which no event has, when that field names no id.
func copyEventID(item contracts.Envelope) int64 {
	id, _ := strconv.ParseInt(item.SourceEventID, 10, 64)
	return id
}

// issueCopyReaders writes the readers term that issueCopyVisible and issueCopyAdvancesAtEvents share.
// viewers, sees and session name the statement's parameters.
func issueCopyReaders(viewers, sees, session string) string {
	return `with readers as (
		select case when ` + session + `::text = '' then viewer else viewer || jsonb_build_object(
			'session', ` + session + `::text, 'sees', to_jsonb(` + sees + `::text[]), 'lists', to_jsonb(` + sees + `::text[])) end as viewer
		from jsonb_array_elements(` + viewers + `::jsonb) as v(viewer)
	) `
}

// issueCopyVisible reads the same row rules as the API's issue, ask and document reads.
// A session reader's project list is the verdict of the outbox's existing session-sight read.
// Projectless references retain each tied person's party and session-content rules too.
var issueCopyVisible = issueCopyReaders("$4", "$5", "$6") + `
	select 'issue', i.key from issues i where i.key = any($1::text[])
		and not exists (select 1 from readers r where not ` + access.ProjectClause("i.project_key", "r.viewer") + `)
	union all
	select 'ask', a.id::text from asks a where a.id = any($2::text[]::uuid[])
		and not exists (select 1 from readers r where not ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "r.viewer") + `)
	union all
	select 'artifact', ar.id::text from artifacts ar where ar.id = any($3::text[]::uuid[])
		and not exists (select 1 from readers r where not ` + access.DocumentClause("ar", "r.viewer") + `)
	union all
	select 'priority', '' where not exists (select 1 from readers r where not ` + access.OpenClause("r.viewer") + `)`

// issueCopyAdvancesAtEvents walks each event of $1 at its own time (eventmask.AdvancesAtEventsSQL).
// Each issue above the subject must pass every reader's present project sight.
var issueCopyAdvancesAtEvents = issueCopyReaders("$2", "$3", "$4") + eventmask.AdvancesAtEventsSQL("$1",
	"not exists (select 1 from readers r where not "+access.ProjectClause("i.project_key", "r.viewer")+")", refs.IssueDepthCap)

// hidden reads which references reader cannot see, in one statement (issueCopyVisible).
// Where an inherited entry may cross a hidden issue, a second statement walks each such event
// (issueCopyAdvancesAtEvents). It walks every such event of the scope, not only reader's copies:
// prepareIssues keeps the answer for the pass, so a later fallback copy of reader sends no statement.
// Session readers use the projects that the pass's session-sight read allowed.
func (scope *issueCopyScope) hidden(ctx context.Context, deps Deps, readers *deliverymask.Readers, reader deliverymask.Reader, sees []string) (eventmask.Hidden, error) {
	viewers, err := readers.ReferenceViewers(ctx, reader)
	if err != nil {
		return eventmask.Hidden{}, err
	}
	rows, err := deps.Store.Pool.Query(ctx, issueCopyVisible, scope.issues, scope.askIDs, scope.artifactIDs, viewers, sees, reader.Session)
	if err != nil {
		return eventmask.Hidden{}, fmt.Errorf("read the references a bus reader sees: %w", err)
	}
	defer rows.Close()
	visible := map[[2]string]bool{}
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			return eventmask.Hidden{}, err
		}
		visible[[2]string{kind, id}] = true
	}
	if err := rows.Err(); err != nil {
		return eventmask.Hidden{}, err
	}
	// Match UUID rows by canonical text, but mark each hidden id with its original spelling.
	// An invalid id has no row and stays hidden. Empty issue keys are not removed.
	unseen := func(kind string, names []string, canonical map[string]string) map[string]bool {
		var marked map[string]bool
		for _, name := range names {
			id := name
			if parsed, held := canonical[name]; held {
				id = parsed
			}
			if !visible[[2]string{kind, id}] {
				if marked == nil {
					marked = map[string]bool{}
				}
				marked[name] = true
			}
		}
		return marked
	}
	hidden := eventmask.Hidden{
		Issues: unseen("issue", scope.issues, nil), Asks: unseen("ask", scope.asks, scope.askOf), Artifacts: unseen("artifact", scope.artifacts, scope.artifactOf),
		Priorities: !visible[[2]string{"priority", ""}],
	}
	rows.Close()
	var walks []int64
	for id, read := range scope.reads {
		if read.NeedsAdvancesWalk(hidden) {
			walks = append(walks, id)
		}
	}
	if len(walks) > 0 {
		hidden.AdvancesAt, err = eventmask.ReadAdvancesAtEvents(ctx, deps.Store.Pool, issueCopyAdvancesAtEvents,
			walks, viewers, sees, reader.Session)
		if err != nil {
			return eventmask.Hidden{}, err
		}
	}
	return hidden, nil
}

// prepareIssues reads reference sight once for each reader that needs it.
// A reader whose copies name no reference and hold no advances entry reads nothing.
// It stays unjudged so a later relevant copy can still require a read.
// Session readers reuse the pass's session-sight verdicts (issueSight).
// Each reader's statements hold the outbox gate together (lanes.statement).
func (m *copyMasks) prepareIssues(ctx context.Context, copies []maskedCopy) error {
	if m.issueScope == nil {
		return nil
	}
	for _, copy := range copies {
		reader := copy.reader
		if _, judged := m.issueHidden[reader]; judged {
			continue
		}
		if read, found := m.issueScope.reads[copyEventID(copy.item)]; !found || !needsReferenceSight(read) {
			continue
		}
		sees := []string{}
		if !reader.Shared {
			for _, project := range m.issueScope.projects {
				seen, err := m.issueSight(reader.Session, project)
				if err != nil {
					return err
				}
				if seen {
					sees = append(sees, project)
				}
			}
		}
		var hidden eventmask.Hidden
		if err := m.deps.lanes.statement(func() error {
			var err error
			hidden, err = m.issueScope.hidden(ctx, m.deps, m.readers, reader, sees)
			return err
		}); err != nil {
			return err
		}
		if m.issueHidden == nil {
			m.issueHidden = map[deliverymask.Reader]eventmask.Hidden{}
		}
		m.issueHidden[reader] = hidden
	}
	return nil
}

// masksIssues reports whether the issue mask must inspect item's payload.
// A missing scope entry needs inspection so maskIssues can return its error.
func (m *copyMasks) masksIssues(item contracts.Envelope, reader deliverymask.Reader) bool {
	if m.issueScope == nil {
		return false
	}
	read, found := m.issueScope.reads[copyEventID(item)]
	if !found {
		return true
	}
	if !needsReferenceSight(read) {
		return false
	}
	hidden, judged := m.issueHidden[reader]
	if !judged {
		return true
	}
	return len(hidden.Issues)+len(hidden.Asks)+len(hidden.Artifacts) > 0 || (hidden.Priorities && read.HasAdvances) || read.NeedsAdvancesWalk(hidden)
}

// maskIssues applies the sight that prepareIssues read.
// Shared readers get withheld markers. Earlier markers always stay.
// reread is true only when the delivery mask changed the payload.
// Missing payload or sight reads fail this copy, so no unjudged copy is sent.
func (m *copyMasks) maskIssues(event envelopeEvent, reader deliverymask.Reader, reread bool) (json.RawMessage, bool, bool, error) {
	read, found := m.issueScope.reads[event.ID]
	hidden, judged := m.issueHidden[reader]
	switch {
	case !found:
		if err := m.issueScope.unread[event.ID]; err != nil {
			return nil, false, false, err
		}
		return nil, false, false, fmt.Errorf("the pass read no references of event %d", event.ID)
	case !judged && needsReferenceSight(read):
		return nil, false, false, fmt.Errorf("the pass read no reference sight of event %d's reader", event.ID)
	case reread:
		var err error
		if read, err = eventmask.ReadIssues(event.Type, event.Payload); err != nil {
			return nil, false, false, err
		}
	}
	return read.Mask(event.Type, event.ID, hidden, reader.Shared)
}

func scopeProjects(scope *issueCopyScope, projects map[string]struct{}) {
	if scope != nil {
		for _, project := range scope.projects {
			projects[project] = struct{}{}
		}
	}
}

func scopeSight(read access.SessionSight) func(string, string) (bool, error) {
	return func(session, project string) (bool, error) { return sightOf(read, nil, session, project) }
}

// batchCopySight reuses the batch's readLookups verdicts and the withholdUnseenHolders verdicts.
// A session that neither read covered returns an error, so no unjudged copy is sent.
func batchCopySight(chains []*chain) func(string, string) (bool, error) {
	reads := map[string]access.SessionSight{}
	var routeSight *batchSight
	for _, c := range chains {
		for _, send := range c.sends {
			if routeSight == nil {
				routeSight = send.event.copySight
			}
			if forward := send.dest.forward; forward != nil && forward.reachesHolder() {
				reads[forward.holder] = forward.copySight
			}
		}
	}
	if routeSight != nil {
		for session := range routeSight.sessions {
			if _, holderRead := reads[session]; !holderRead {
				reads[session] = routeSight.read
			}
		}
	}
	return func(session, project string) (bool, error) {
		read, found := reads[session]
		if !found {
			return false, fmt.Errorf("the pass read no sight of session %s for project %s", session, project)
		}
		return sightOf(read, nil, session, project)
	}
}

// prepareBatchIssueScope adds referenced projects before readLookups reads session sight.
// A payload error fails the batch, as a failed recipient read does.
func prepareBatchIssueScope(ctx context.Context, deps Deps, events []*batchEvent, want *wanted) error {
	if !slices.ContainsFunc(events, func(event *batchEvent) bool { return event.maskIssueNames }) {
		return nil
	}
	copied := make([]envelopeEvent, 0, len(events))
	for _, event := range events {
		if read, ok := readEnvelopeEvent(event.item); ok {
			copied = append(copied, read)
		}
	}
	scope, err := loadIssueCopyScope(ctx, deps, copied)
	if err != nil {
		return err
	}
	if scope != nil {
		for _, event := range copied {
			if err := scope.unread[event.ID]; err != nil {
				return err
			}
		}
	}
	scopeProjects(scope, want.projects)
	for _, event := range events {
		event.issueScope = scope
	}
	return nil
}

// loadFallbackIssueScope reads payloads in the form envelope encodes them, without building envelopes.
// It adds no statement when no project is private and no member is limited.
// A payload error stays with its event, so decideFallbackCopy retries only that event's rows.
func loadFallbackIssueScope(ctx context.Context, deps Deps, events map[int64]fallbackEvent) (*issueCopyScope, error) {
	enabled := false
	for _, event := range events {
		enabled = enabled || event.maskIssueNames
	}
	if !enabled {
		return nil, nil
	}
	copied := make([]envelopeEvent, 0, len(events))
	for id, event := range events {
		// loadFallbackEvents decoded this jsonb into JSON values, all of which json.Marshal accepts.
		payload, err := json.Marshal(event.event.Payload)
		if err != nil {
			return nil, fmt.Errorf("encode the payload of event %d: %w", id, err)
		}
		copied = append(copied, envelopeEvent{ID: id, Type: event.event.Type, Payload: payload})
	}
	return loadIssueCopyScope(ctx, deps, copied)
}

// maskExpiredIssueCopy masks an earlier kept copy for its current reader.
// A forward reuses the scope and sight from withholdFromUnseenHolder.
// A new keep reads its own scope. Both reuse the expiry pass's delivery readers.
// Issue sight remains per copy. Earlier withheld markers stay because no mask restores a field.
func maskExpiredIssueCopy(ctx context.Context, deps Deps, masks *copyMasks, item contracts.Envelope, forward *roleForward) (contracts.Envelope, bool, error) {
	scope := forward.issueScope
	project, err := carriedProject(item)
	if err != nil {
		return item, false, err
	}
	if forward.keptFor != "" {
		if scope, err = loadCopyScopeOf(ctx, deps, item); err != nil {
			return item, false, err
		}
	}
	masks.issueScope, masks.issueSight, masks.issueHidden = scope, scopeSight(forward.copySight), nil
	return masks.envelopeFor(ctx, item, forwardReader(forward, project))
}
