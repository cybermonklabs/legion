package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var (
	commentRecipientsQuery      = recipients.Recipients("$1::uuid[]")
	primaryDocumentAuthorsQuery = recipients.PrimaryDocumentAuthors("$1::text[]")
)

type threadRecipient struct {
	sessionID  string
	fromThread bool
}

type architectRoute struct {
	session           string
	alternates        []string
	managed           bool
	scopePending      bool
	routeOutsideScope bool
}

type architectWait uint8

const (
	architectAvailable architectWait = iota
	architectVacant
	architectScopePending
	architectControllerPending
	architectCustodyPending
)

type childArchitectScope struct {
	issue, childProject string
}

type childFactReaders struct {
	outsideScope      map[string]bool
	reofferAllowed    map[string]bool
	routeOutsideScope bool
}

type architectSessionScope struct {
	projects          []string
	registeredService bool
}

const selectIssueArchitect = `
	select h.session
	from issue_role_session_holders h
	join issues owned on owned.key = h.issue_key
	join projects p on p.key = owned.project_key
	where h.issue_key = `

const eligibleIssueArchitect = `
	  and h.role = 'architect' and ` + model.IssueRoleHolderEligibleSQL

var issueArchitectRoutesSQL = `
		select i.key, holder.sessions,
		       case when cardinality(holder.sessions) = 0 then (` + refs.LegionManagedIssueSQL(`
		         select i.key, i.parent_key, i.labels, i.project_key, 0 as depth
		       `) + `) else false end
		from issues i
		cross join lateral (select array(` + selectIssueArchitect + `i.key` + eligibleIssueArchitect + `
			order by h.works_step desc, h.recorded_at desc, h.session collate "C" desc
		) as sessions) holder
		where i.key = any($1::text[])
	`

func loadIssueArchitects(ctx context.Context, db store.Queryer, issueKeys []string) (map[string]architectRoute, error) {
	if len(issueKeys) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, issueArchitectRoutesSQL, issueKeys)
	if err != nil {
		return nil, fmt.Errorf("read the issues' architects: %w", err)
	}
	byIssue := make(map[string]architectRoute, len(issueKeys))
	var issue string
	var sessions []string
	var managed bool
	if _, err := pgx.ForEachRow(rows, []any{&issue, &sessions, &managed}, func() error {
		route := architectRoute{managed: managed}
		if len(sessions) != 0 {
			route.session, route.alternates = sessions[0], slices.Clone(sessions[1:])
		}
		byIssue[issue] = route
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the issues' architects: %w", err)
	}
	return byIssue, nil
}

const privateArchitectProjectsQuery = `select key from projects where key = any($1::text[]) and visibility = 'private'`

func loadPrivateArchitectProjects(ctx context.Context, db store.Queryer, scopes map[childArchitectScope]string) (map[string]bool, error) {
	keys := make(map[string]struct{}, len(scopes))
	for scope := range scopes {
		parent, _ := contracts.IssueProject(scope.issue)
		keys[parent], keys[scope.childProject] = struct{}{}, struct{}{}
	}
	rows, err := db.Query(ctx, privateArchitectProjectsQuery, slices.Collect(maps.Keys(keys)))
	if err != nil {
		return nil, fmt.Errorf("read private projects for architect notices: %w", err)
	}
	private := make(map[string]bool)
	var key string
	if _, err := pgx.ForEachRow(rows, []any{&key}, func() error {
		private[key] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read private projects for architect notices: %w", err)
	}
	return private, nil
}

func (l *lookups) checkChildArchitectScopes(ctx context.Context, readScope func(context.Context, string) architectSessionScope, scopes map[childArchitectScope]string) {
	if len(l.privateArchitectProjects) == 0 && len(l.reofferScopes) == 0 {
		return
	}
	registered := make(map[string]architectSessionScope)
	l.childFactReaders = make(map[childArchitectScope]childFactReaders)
	for scope, routeSession := range scopes {
		parent, named := contracts.IssueProject(scope.issue)
		privateParent, privateChild := l.privateArchitectProjects[parent], l.privateArchitectProjects[scope.childProject]
		checkReoffer := l.reofferScopes[scope] && named
		if !privateParent && !privateChild && !checkReoffer {
			continue
		}
		reofferAllowed := make(map[string]bool)
		outsideScope := func(holder string) bool {
			if holder == "" {
				return false
			}
			entry, read := registered[holder]
			if !read {
				entry = readScope(ctx, holder)
				registered[holder] = entry
			}
			if checkReoffer {
				reofferAllowed[holder] = entry.registeredService || (slices.Contains(entry.projects, parent) &&
					(scope.childProject == "" || slices.Contains(entry.projects, scope.childProject)))
			}
			return !entry.registeredService && ((privateParent && !slices.Contains(entry.projects, parent)) ||
				(privateChild && !slices.Contains(entry.projects, scope.childProject)))
		}
		route := l.architects[scope.issue]
		outside := make(map[string]bool)
		if outsideScope(route.session) {
			outside[route.session] = true
		}
		for _, candidate := range route.alternates {
			if outsideScope(candidate) {
				outside[candidate] = true
			}
		}
		l.childFactReaders[scope] = childFactReaders{
			outsideScope: outside, reofferAllowed: reofferAllowed, routeOutsideScope: outsideScope(routeSession),
		}
	}
}

func addIssueArchitect(item *batchEvent, look lookup, d *destinations) error {
	event := item.event
	if event.IssueKey == nil || !event.Notify {
		return nil
	}
	var childProject string
	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		if comment, _ := commentOf(event); textOf(comment.AskID) != "" {
			return nil
		}
	case "artifact.human_edited":
	case contracts.DispatchChildStatus, contracts.DispatchChildAdded, contracts.DispatchChildRemoved:
		childProject, _ = contracts.IssueProject(model.StoredPayloadString(event.Payload, contracts.DispatchChildKeyField))
	default:
		return nil
	}
	if d.want != nil {
		d.want.copyPolicy = true
	}
	var routeSession string
	if childProject != "" && !item.architectOnly && item.routing.route != nil {
		if session, named := strings.CutPrefix(*item.routing.route, "session:"); named {
			routeSession = session
		}
	}
	excluded := item.architectHandoverSubjects
	if len(item.architectReoffers) != 0 {
		excluded = slices.Clone(excluded)
		for _, copy := range item.architectReoffers {
			excluded = append(excluded, copy.Subject)
		}
	}
	route, err := look.issueArchitect(*event.IssueKey, childProject, routeSession, excluded...)
	if item.routing.route != nil && ((childProject != "" && err != nil) || route.routeOutsideScope) {
		address := *item.routing.route
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool { return dest.id == address })
	}
	if err != nil {
		return err
	}
	var reoffer *architectReoffer
	if len(item.architectReoffers) != 0 && (route.session == "" || route.scopePending || !d.allowsRoutineSession(route.session)) {
		if fallback, eligible := look.reofferArchitect(*event.IssueKey, childProject, item.architectReoffers, item.architectHandoverSubjects); eligible != nil {
			route, reoffer = fallback, eligible
		} else if route.session == "" {
			route.scopePending = true
		}
	}
	switch {
	case route.session == "" && route.scopePending:
		d.awaitingArchitect = architectScopePending
	case route.session == "":
		if route.managed || item.architectOnly || len(item.architectHandoverSubjects) != 0 {
			d.awaitingArchitect = architectVacant
		}
	case event.Actor.SameAs(model.Actor{Kind: "session", ID: route.session}):
		return nil
	case route.scopePending:
		d.awaitingArchitect = architectScopePending
		subject := d.sessionSubject(route.session)
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool { return dest.subject == subject })
	case item.architectCustodyUnavailable:
		d.awaitingArchitect = architectCustodyPending
	case !d.allowsRoutineSession(route.session):
		if d.copyErr == nil {
			d.awaitingArchitect = architectControllerPending
		}
	default:
		if dest := d.addDirectSession(route.session, "publish issue architect notice to", route.session, model.RecipientReasonArchitect, true); dest != nil {
			dest.architectNotice = true
			dest.architectReoffer = reoffer
		}
	}
	return nil
}

func loadCommentRecipients(ctx context.Context, db store.Queryer, commentIDs []string) (map[string][]threadRecipient, error) {
	if len(commentIDs) == 0 {
		return map[string][]threadRecipient{}, nil
	}
	return loadThreadRecipients(ctx, db, "load comment recipients", commentRecipientsQuery, commentIDs)
}

func loadPrimaryDocumentAuthors(ctx context.Context, db store.Queryer, issueKeys []string) (map[string][]string, error) {
	if len(issueKeys) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load primary document authors", primaryDocumentAuthorsQuery, issueKeys)
}

func loadKeyedSessions(ctx context.Context, db store.Queryer, what, query string, keys []string) (map[string][]string, error) {
	rows, err := db.Query(ctx, query, keys)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	sessions := map[string][]string{}
	var key, sessionID string
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID}, func() error {
		sessions[key] = append(sessions[key], sessionID)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return sessions, nil
}

func loadThreadRecipients(ctx context.Context, db store.Queryer, what, query string, keys []string) (map[string][]threadRecipient, error) {
	rows, err := db.Query(ctx, query, keys)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	threads := map[string][]threadRecipient{}
	var key, sessionID string
	var how pgtype.DriverBytes
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID, &how}, func() error {
		threads[key] = append(threads[key], threadRecipient{sessionID: sessionID, fromThread: string(how) != recipients.HowDocument})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return threads, nil
}

func takesPrimaryAuthors(event model.Event, routing routing) bool {
	tells, unrouted := recipients.TellsSpecCredits(ruledEvent(event))
	return tells && (!unrouted || recipients.ReachesSpecCredits(routing.route, routing.claimant))
}

func takesClaimantRoute(event model.Event, claimant string) bool {
	return claimant != "" && recipients.TellsClaimant(ruledEvent(event))
}

func ruledEvent(event model.Event) recipients.Event {
	var payload recipients.Payload
	if opened, err := model.AskOpened.Payload(event); err == nil {
		payload.Under, payload.AskedOf = opened.Under, textOf(opened.AskedOf)
	}
	return recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: payload,
	}
}

func (d Deps) recipientsOf(event *batchEvent) []eventRecipient {
	rows := d.lookupPathRecipients(event)
	for _, tried := range d.roleTries(event) {
		index := slices.IndexFunc(rows, func(row eventRecipient) bool {
			return row.Kind == tried.Kind && row.Addressee == tried.Addressee
		})
		if index < 0 {
			rows = append(rows, tried)
			continue
		}
		rows[index].try = tried.try
	}
	return rows
}

// lookupPathRecipients is the rows of event_recipients that the record of an event with no mark
// adds for its list's destinations with a reason: one for each role, whether the event reached it or
// not, and one for each session that the event reached: one an earlier
// batch reached (pendingEvent.destinations, its published_destinations) or this batch did
// (outcome.reached, which settleEvent set). The write of a marked event recorded its other rows at
// its commit, so its record adds the architect's alone, which no arm of the write names.
// A session's row records a copy that reached it, so its full read lists the event from the
// row's write. Evidence from a fast batch alone needs the batch's live take; a persisted or
// single-acknowledged subject of the same addressee does not.
// A send that failed, was held back or waits on a mention writes no row of its session until
// a later batch reaches it, and a destination NATS refused for good never does.
//
// A session past native.NativeSessionIDMaxBytes, Envoy's bound on a session id, gets no row, so
// every session row stays inside event_recipients_session's entry limit and none fails the batch's
// one record statement (recipients.Statement says why). The batch that reached it names it in the
// log.
func (d Deps) lookupPathRecipients(event *batchEvent) []eventRecipient {
<<<<<<< HEAD
	alone := event.outcome.reached
	if len(event.outcome.batched) != 0 {
		alone = slices.DeleteFunc(slices.Clone(alone), func(subject string) bool {
			return slices.Contains(event.outcome.batched, subject)
		})
	}
=======
	if event.marked {
		return nil
	}
	reachedWhileHeldAlone := event.reachedWhileHeldAlone()
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	var rows []eventRecipient
	for index, dest := range event.destinationsOf {
		if dest.intent != nil || dest.reason == "" || event.marked && dest.reason != model.RecipientReasonArchitect {
			continue
		}
		recorded := reachedAddressee(event.destinations, dest)
		if dest.role == "" && !recorded && !reachedAddressee(event.outcome.reached, dest) {
			continue
		}
		row := eventRecipient{Kind: model.RecipientKindRole, Addressee: dest.role, Reason: dest.reason, Follows: dest.followsThread,
			Place: index + 1, WhileHeld: reachedWhileHeldAlone(dest)}
		if dest.role == "" {
			session, ok := subjectnames.AgentSession(dest.subject)
			if !ok {
				continue
			}
			row.Kind, row.Addressee = model.RecipientKindSession, session
		}
		if row.Kind == model.RecipientKindSession && len(row.Addressee) > native.NativeSessionIDMaxBytes {
			if !recorded {
				d.log().Warn("dispatch outbox: a session id is past Envoy's bound, so the event has no row for the session it reached",
					"event_id", event.event.ID, "reason", row.Reason, "bytes", len(row.Addressee))
			}
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

// reachedWhileHeldAlone returns the function that reports whether e reached a destination only by copies
// that count while this outbox holds the lock. Call it for the event, not once for each recipient: it goes
// through the event's subjects, and the whole batch waits for the event's rows.
func (e *batchEvent) reachedWhileHeldAlone() func(dest destination) bool {
	whileHeld := make(map[string]bool, len(e.outcome.whileHeld))
	for _, subject := range e.outcome.whileHeld {
		whileHeld[subject] = true
	}
	outside := slices.DeleteFunc(slices.Clone(e.outcome.reached), func(subject string) bool { return whileHeld[subject] })
	return func(dest destination) bool {
		return reachedAddressee(e.outcome.whileHeld, dest) && !reachedAddressee(e.destinations, dest) && !reachedAddressee(outside, dest)
	}
}

// reachedAddressee reports whether subjects hold a form of dest's own subject (subjectnames.OldForm)
// or, where dest is a session, another subject of that session (subjectnames.SessionOfSubject): the
// build that recorded a copy can have sent it on another form than this one selects.
func reachedAddressee(subjects []string, dest destination) bool {
	if slices.Contains(subjects, dest.subject) {
		return true
	}
	own := subjectnames.OldForm(dest.subject)
	if slices.ContainsFunc(subjects, func(subject string) bool { return subjectnames.OldForm(subject) == own }) {
		return true
	}
	session, ok := subjectnames.AgentSession(dest.subject)
	return ok && slices.ContainsFunc(subjects, func(subject string) bool {
		named, ok := subjectnames.SessionOfSubject(subject)
		return ok && named == session
	})
}

func insertRecipientRows(rowsOfEvents string) string {
	return `insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, follows_thread)
		select e.id, r.kind, r.addressee, r.reason, r.place, ` + model.PersonWordsSQL("e") + `, false, e.created_at, r.follows_thread
		from ` + rowsOfEvents + `
		order by e.id, r.kind, r.addressee
		on conflict (event_id, addressee_kind, md5(addressee)) do nothing`
}

// Role rows name roles, not holders; resolveRoleHolders chooses the holder at delivery.
func (d *destinations) addRecipients(event model.Event, rows []eventRecipient) {
	comment, _ := commentOf(event)
	for _, row := range rows {
		if row.Reason == model.RecipientReasonArchitect {
			continue
		}
		label, id := recipientLabels[row.Reason], row.Addressee
		if (row.Kind == model.RecipientKindRole && row.Reason != model.RecipientReasonController) || row.Reason == model.RecipientReasonRoute {
			id = row.Kind + ":" + row.Addressee
		}
		added := len(d.list)
		switch {
		case row.Kind == model.RecipientKindRole && row.Reason == model.RecipientReasonRoute:
			d.addRoutineRole(row.Addressee, id)
		case row.Kind == model.RecipientKindRole:
			if row.Reason == model.RecipientReasonAnswerParty {
				d.noteCopyRole(row.Addressee)
			}
			d.addRole(row.Addressee, label, id, row.Reason)
		case row.Reason == model.RecipientReasonAnswerParty:
			d.addDirectSession(row.Addressee, label, id, row.Reason, false)
		case d.allowsRoutineSession(row.Addressee):
			d.addDirectSession(row.Addressee, label, id, row.Reason, true)
		}
		if len(d.list) > added {
			d.list[added].followsThread = row.Follows
			if row.Undecided && comment.ID != "" {
				d.list[added].undecided, d.list[added].postIntentComment = true, comment.ID
			}
		}
	}
}

// Rows record no arm, so credits cannot distinguish primary-document and author-route labels.
var recipientLabels = map[string]string{
	model.RecipientReasonRoute:            "publish route",
	model.RecipientReasonClaimant:         "publish claimant route to",
	model.RecipientReasonCredit:           "publish author route to",
	model.RecipientReasonAuthor:           "publish author route to",
	model.RecipientReasonFollower:         "publish follower route to",
	model.RecipientReasonAnswerParty:      "publish answer party route to",
	model.RecipientReasonPreviousClaimant: "publish claim change to",
	model.RecipientReasonController:       "controller feed",
	model.RecipientReasonCheckInChange:    "publish check-in change to",
}

type recipientFilter struct {
	actor model.Actor
	seen  map[string]bool
}

func newRecipientFilter(event model.Event) *recipientFilter {
	return &recipientFilter{actor: event.Actor, seen: map[string]bool{}}
}

func (f *recipientFilter) keep(sessionID string) bool {
	if f.seen[sessionID] || f.actor.SameAs(model.Actor{Kind: "session", ID: sessionID}) {
		return false
	}
	f.seen[sessionID] = true
	return true
}
