package outbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// resolveDestinations gives every event of a batch that has an owner and can be read its envelope
// and destinations (eventDestinations), reading the followers, authors, recipients and failed
// mentions all of them need at once (loadLookups), a not-due event's as a due one's: its
// destinations are what it holds its owner's later events back from (planChains). An event whose
// envelope cannot be built has no destination, and the error backs it off. A lookup that failed
// because ctx ended - a recipient read the process's stop cancelled (loadLookups) - marks its event
// resolveLost, which releases it as a send the stop cut off does (settleEvent). An event whose list
// ends at a recipient read that failed is incomplete (unansweredRecipients, batchEvent.incomplete).
// At the end a session's copy goes from the list where the session's person may not see the event's
// project now, and keeps the error that its send then fails with where that could not be read
// (leaveOutUnseenCopies).
func resolveDestinations(ctx context.Context, deps Deps, events []*batchEvent) error {
	var resolvable []*batchEvent
	dependencySources := make(map[string]struct{})
	ownSources := make(map[string]struct{})
	var finalized []int64
	var sourceEvents []taskSourceEvent
	want := newWanted()
	var notices placedNotices
	for _, event := range events {
		if event.failure != nil || event.owner == "" {
			continue
		}
		build := envelope
		if deps.counting && !event.fullCountPayload {
			build = countEnvelope
		}
		item, err := build(event.event, event.slug, event.record)
		if err == nil {
			if err = item.Validate(); err != nil {
				err = fmt.Errorf("validate envelope: %w", err)
			}
		}
		if err != nil {
			event.resolveErr = err
			continue
		}
		event.item = item
		if deps.snapshot == nil {
			if err := notices.add(event); err != nil {
				event.resolveErr = err
				continue
			}
		}
		resolvable = append(resolvable, event)
		if source, wakes, own := taskDependencySource(event.event, event.record); wakes {
			dependencySources[source] = struct{}{}
			if own {
				ownSources[source] = struct{}{}
			}
			if event.event.Type == "pull_request.finalized" {
				finalized = append(finalized, event.event.ID)
			}
		}
		if source, wakes := taskHolderSource(event.event, event.record); wakes {
			sourceEvents = append(sourceEvents, taskSourceEvent{id: event.event.ID, source: source})
		}
		_, _ = eventDestinations(event, want)
	}
	// The lookups' statements run one after another, and the gate is held from the first to the
	// last (lanes.statement), so no other batch's statement is run between two of them.
	var found *lookups
	var dependentIssues map[string][]taskDependentIssue
	var grantTargets, joinedTargets map[int64][]taskDependentIssue
	var dependencyErr error
	db := deps.queryer()
	if err := deps.lanes.statement(func() error {
		var err error
		found, err = loadLookups(ctx, db, deps.relaying, want)
		if err != nil {
			return err
		}
		if len(dependencySources) != 0 {
			dependentIssues, dependencyErr = readTaskDependentIssues(ctx, db, slices.Sorted(maps.Keys(dependencySources)),
				slices.Sorted(maps.Keys(ownSources)), deps.TaskPlanDependents)
		}
		if dependencyErr == nil && len(sourceEvents) != 0 {
			grantTargets, dependencyErr = readTaskGrantWakeTargets(ctx, db, sourceEvents)
		}
		if dependencyErr == nil && len(finalized) != 0 {
			joinedTargets, dependencyErr = readTaskJoinedWakeTargets(ctx, db, finalized)
		}
		notices.hideOrigins(ctx, deps)
		return nil
	}); err != nil {
		return err
	}
	for _, event := range resolvable {
		to, err := eventDestinations(event, found)
		source, wakes := taskHolderSource(event.event, event.record)
		if wakes {
			if dependencyErr != nil {
				err = errors.Join(err, dependencyErr)
			} else {
				targets := slices.Clone(grantTargets[event.event.ID])
				if _, dependents, own := taskDependencySource(event.event, event.record); dependents {
					for _, target := range dependentIssues[source] {
						if target.issue != source || own {
							targets = append(targets, target)
						}
					}
				}
				targets = append(targets, joinedTargets[event.event.ID]...)
				for _, target := range targets {
					dest, buildErr := taskDependentDestination(event.item, event.event.ID, target)
					if buildErr != nil {
						err = errors.Join(err, buildErr)
						continue
					}
					to.addDestination(dest)
				}
			}
		}
		event.destinationsOf, event.resolveErr = to.list, err
		event.directRefusals, event.accountedIntents = to.directRefusals, to.accountedIntents
		event.resolveLost = lostToContextEnd(ctx, event.resolveErr)
		var unanswered *unansweredRecipients
		event.incomplete = errors.As(event.resolveErr, &unanswered)
		event.unread = event.incomplete || wakes && dependencyErr != nil
		event.intents = found.intentsOfEvent(event.event.ID)
	}
	leaveOutUnseenCopies(ctx, deps, resolvable)
	if deps.snapshot == nil {
		tellOwnSubjects(ctx, deps, resolvable)
	}
	return nil
}

// destinations is what one event is sent to, each subject once.
type destinations struct {
	project        string
	copyForm       subjectnames.SessionCopyForm
	list           []destination
	seen           map[string]struct{}
	directRefusals map[string]struct{}
	// intentTargets are the targets of this event's delivery intents (D4), the mentions it
	// carries, and commentID the id of its comment, for a comment event that has intents. The
	// comment's other copies go on their chains behind those intents, where the attempts of these
	// mentions, and of no other mention of the comment, decide each one's skip or dedupe key
	// (decidePostIntentCopy). lostAnswers are the ids of those whose answer was lost.
	intentTargets []string
	lostAnswers   []string
	commentID     string
	// followers are the sessions the comment's thread reaches because they follow it, whose
	// copies say so (destination.followsThread).
	followers map[string]bool
	// eventID is the event's id, which tells a mention of the comment that was out when an edit was
	// written from one that a later edit made. undecided holds, for each session that is kept only
	// for a mention of an earlier event (keepsForMention), the comment whose attempts decide its copy
	// (destination.undecided).
	eventID   int64
	undecided map[string]string

	accountedIntents []string
}

// markPostIntentCopy marks dest, a copy of a comment event that has delivery intents, as one D4
// decides behind that event's mention intents on its session's chain (decidePostIntentCopy), and
// leaves every other copy as it is.
func (d *destinations) markPostIntentCopy(dest *destination) {
	if d.commentID != "" {
		dest.postIntentComment = d.commentID
		dest.postIntentTargets = d.intentTargets
		dest.postIntentLost = d.lostAnswers
	}
}

func (d *destinations) add(subject, label, id string) {
	d.addDestination(destination{subject: subject, label: label, id: id})
}

func (d *destinations) addDestination(dest destination) {
	if _, ok := d.seen[dest.subject]; ok {
		return
	}
	d.seen[dest.subject] = struct{}{}
	d.list = append(d.list, dest)
}

const invalidDirectSubject = "session ID is not one literal NATS subject token"

func (d *destinations) addDirectSession(sessionID, label, id, reason string) {
	if !native.ValidSubjectToken(sessionID) {
		if d.directRefusals == nil {
			d.directRefusals = make(map[string]struct{})
		}
		d.directRefusals[contracts.LegacyAgentSubject(sessionID)] = struct{}{}
		return
	}
	placed, err := d.copyForm.Place(d.project, sessionID)
	dest := destination{subject: placed.Subject, topic: placed.Topic, unnamed: err, label: label, id: id, reason: reason}
	d.markPostIntentCopy(&dest)
	if comment, ok := d.undecided[sessionID]; ok {
		dest.undecided, dest.postIntentComment = true, comment
	}
	d.addDestination(dest)
}

// mentionDecidesCopy reports whether a mention this event carries an intent of decides the copy
// bound for sessionID, which keepsForMention asks for the two rules that would otherwise leave a
// session out.
//
// A copy kept so is decided behind the intent on the session's chain (decidePostIntentCopy):
// skipped where that mention reached the session, sent under the failed mention's key where it did
// not (D4). Only a session: target is read, and a role: target is not: one role mention no session
// is pinned to yet would otherwise keep every credit of the document.
func (d *destinations) mentionDecidesCopy(sessionID string) bool {
	return slices.Contains(d.intentTargets, "session:"+sessionID)
}

// keepsForMention reports whether a mention of the comment keeps a copy for sessionID, which the two
// rules that would otherwise leave a session out ask before they drop it
// (addAuthorRoutes.considerCredit, threadLeave.keeps): the credits of a document on an issue a
// session claims, and a session that left the thread. One this event carries an intent of keeps it
// (mentionDecidesCopy). One of an earlier event with an attempt that failed or is still being sent
// keeps it undecided: every attempt of that mention, as the copy's turn reads them, decides the copy
// (decideUndecidedCopy). A role's mention keeps none before an attempt names sessionID (mentionOutcomes),
// for the reason that mentionDecidesCopy gives.
func (d *destinations) keepsForMention(mentions mentionOutcomes, sessionID string) bool {
	if d.mentionDecidesCopy(sessionID) {
		return true
	}
	first, missed := mentions.missed[sessionID]
	if !missed || first > d.eventID {
		return false
	}
	if d.undecided == nil {
		d.undecided = map[string]string{}
	}
	d.undecided[sessionID] = mentions.comment
	return true
}

func (d *destinations) addSessions(sessionIDs []string, label, reason string) {
	for _, sessionID := range sessionIDs {
		d.addDirectSession(sessionID, label, sessionID, reason)
	}
}

// eventDestinations lists item's destinations in the order they are recorded: its owner's
// topic (item.item.Topic), then - for an event that
// notifies and is not a targeted message - its owner's route, its claimant route, its primary
// document's sessions and its author routes, then its follower routes, the agents and roles an
// answer's text names, the previous claimant's notice and the sessions of a check-in change.
// For a marked event those recipients are the rows recorded for it, in their places, with no
// lookup of any of them (addRecipients), also when this build does not decode its payload.
// An unmarked event that it does not decode goes to its owner's topic alone, and one that
// notifies and is of a type it does not declare to its owner's route too. A session a mention
// of the comment is on its way to, or reached, is listed all the same: its copy is decided
// once its turn comes behind that mention (decidePostIntentCopy). A lookup that fails, or a
// route that does not parse, ends the list there: the destinations before it are returned with
// the error, which backs the event off once they are sent. So a recipient read the batch has
// no answer for (unansweredRecipients) still lets the owner topic, the route and the claimant
// go first.
func eventDestinations(item *batchEvent, look lookup) (*destinations, error) {
	event := item.event
	d := &destinations{project: item.project(), copyForm: item.copyForm, seen: map[string]struct{}{}, eventID: event.ID}
	// Owner subjects need no recipient lookup. Build them only on the send-planning pass.
	if _, collecting := look.(*wanted); !collecting {
		for _, subject := range ownerSubjects(event, item.item) {
			d.add(subject, "publish owner topic", subject)
		}
	}
	if _, undecoded := event.Payload.(model.UndecodedEventPayload); undecoded && !item.marked && event.Type != model.ControllerFeedEventType {
		if event.Notify && !model.DeclaresEventPayload(event.Type) {
			return d, addRoute(d, item.routing.route)
		}
		return d, nil
	}
	message, _ := messageOf(event)
	targeted := (event.Type == "message.created" || event.Type == "message.answered") && textOf(message.Target) != ""
	var eventIntents []eventIntent
	if targeted || mayCarryIntents(event) {
		eventIntents = look.intentsOfEvent(event.ID)
	}
	d.intentTargets, d.commentID = intentTargetsOf(eventIntents), intentCommentOf(eventIntents)
	d.lostAnswers = lostAnswersOf(eventIntents)
	for _, ei := range eventIntents {
		if ei.intent.State != model.IntentPending {
			d.accountedIntents = append(d.accountedIntents, ei.intent.ID)
		}
		if ei.intent.Attempt != 1 || ei.intent.State != model.IntentPending || ei.leftToLater {
			continue
		}
		intentCopy := ei.intent
		d.accountedIntents = append(d.accountedIntents, intentCopy.ID)
		d.addDestination(destination{
			subject: intentSubject(intentCopy.ID),
			label:   "relay delivery intent",
			id:      intentCopy.ID,
			intent:  &intentCopy,
		})
	}
	if item.marked {
		d.addRecipients(event, item.recipients)
		return d, nil
	}
	if event.Type == model.ControllerFeedEventType {
		role := contracts.ControllerRoleToken(strings.ToLower(event.Project))
		d.addRole(role, "controller feed", role, model.RecipientReasonController)
		return d, nil
	}
	routing := item.routing
	if event.Notify && !targeted {
		if err := addRoute(d, routing.route); err != nil {
			return d, err
		}
		addClaimantRoute(event, routing.claimant, d)
		// From here a copy to a follower of the comment's thread says so, whether the spec's
		// credit or the thread added it: leaving the thread stops it either way, where it would
		// stop neither the route's copy nor the claimant's, added above.
		credited := len(d.list)
		if err := addPrimaryDocumentAuthors(event, routing, look, d); err != nil {
			return d, err
		}
		if err := addAuthorRoutes(event, routing, look, d); err != nil {
			return d, err
		}
		for index := credited; index < len(d.list); index++ {
			d.list[index].followsThread = d.followers[d.list[index].id]
		}
	}
	if sessionID := followerSession(event); item.asksUnfollow && sessionID != "" {
		d.addDirectSession(sessionID, "publish unsubscribe request to", sessionID, model.RecipientReasonAuthor)
	}
	if err := addFollowerRoutes(event, look, d); err != nil {
		return d, err
	}
	addAnswerParties(event, d)
	addPreviousClaimant(event, d)
	addCheckInSessions(event, d)
	return d, nil
}

// addRoute adds the owner's route: a session route is the session's own subject, and a role route
// its role topic, which the batch forwards to the role's holder (resolveRoleHolders).
func addRoute(d *destinations, route *string) error {
	if route == nil || *route == "" {
		return nil
	}
	parsed, err := model.ParseRoute(*route)
	if err != nil {
		return fmt.Errorf("parse route %q: %w", *route, err)
	}
	switch parsed.Kind {
	case "role":
		d.addRole(parsed.ID, "publish route", *route, model.RecipientReasonRoute)
	case "session":
		d.addDirectSession(parsed.ID, "publish route", *route, model.RecipientReasonRoute)
	default:
		return fmt.Errorf("unsupported route %q", *route)
	}
	return nil
}

func (d *destinations) addRole(role, label, id, reason string) {
	dest := destination{subject: subjectnames.RoleTopic(role), label: label, id: id, role: role, reason: reason}
	d.markPostIntentCopy(&dest)
	d.addDestination(dest)
}

// addClaimantRoute delivers a person's answer, comment or untargeted message on an issue - and
// the edit or the delete of a post of either kind - to
// claimant, the session that holds the issue's claim, on its own topic. Otherwise it reaches the
// claimant only when the claimant subscribed to the whole issue, or happens to be the route, a
// follower of the ask, or an author the thread or document names, and the session working the
// issue misses what a person told it there. Only a person's event qualifies (Actor.Kind "user"):
// an agent's events reach nobody new through here, even the ones that notify. A new comment the
// claimant's own mention of it delivers is left to that mention (decidePostIntentCopy); a claimant
// whose mention failed gets this copy instead, and the comment's edit, delete, resolution and
// reopening are never left to it. A person's change of the nodes of the issue's tree and their
// question in it that names nobody to answer it reach the claimant too.
// Only unmarked events use publish-time claims; a marked event keeps the claim its rows were recorded by.
// The claimant's ordinary agent subject shares ordering and deduplication with its other routes.
// Whether the route applies at all - a person's event, on an issue a session claims, that a
// claimant is told about - is takesClaimantRoute, the one predicate addAuthorRoutes reads too.
func addClaimantRoute(event model.Event, claimant string, d *destinations) {
	if !takesClaimantRoute(event, claimant) {
		return
	}
	d.addDirectSession(claimant, "publish claimant route to", claimant, model.RecipientReasonClaimant)
}

// addPreviousClaimant tells a session that lost an issue's claim, on its own topic: a takeover
// (another agent claimed an issue this session's claim was on, because the listener no longer
// lists this session as live) and a release somebody else made. Like the follower routes this
// ignores Notify — the losing session must hear it whoever acted, and it would otherwise learn
// only by subscribing to the whole issue.
func addPreviousClaimant(event model.Event, d *destinations) {
	change, _ := claimChangeOf(event)
	if change.Previous == nil {
		return
	}
	lost := change.Previous.Actor
	if lost.Kind != "session" || lost.ID == "" || event.Actor.SameAs(lost) {
		return
	}
	d.addSessions([]string{lost.ID}, "publish claim change to", model.RecipientReasonPreviousClaimant)
}

func addCheckInSessions(event model.Event, d *destinations) {
	if event.Type != model.CheckInChanged {
		return
	}
	for _, member := range []string{"session_id", "previous_session_id"} {
		if sessionID := model.StoredPayloadString(event.Payload, member); sessionID != "" {
			d.addDirectSession(sessionID, recipientLabels[model.RecipientReasonCheckInChange], sessionID, model.RecipientReasonCheckInChange)
		}
	}
}

// addFollowerRoutes delivers an ask's answer, edit, hand-back, resolution, and every reply on it
// to each session following the ask (the asker, every session that replied, and any session a
// human added), on the session's own topic, in the order they followed it. Unlike the route and
// author routes this ignores Notify: an agent's reply on an ask must still reach the other
// followers, who otherwise learn of it only by subscribing to the whole issue. A quiet ask.edited
// (model.AskEditEventPayload.Quiet: a version move of an approval request that an earlier version
// already moved since it was opened or last handed back, or a settlement's move that keeps the
// request waiting on the human because the new version, which a settlement wrote, holds byte for
// byte the text of the version it names, docs.MoveApprovalAsk) reaches no follower, and neither
// does a quiet ask.resolved (model.AskEventPayload.Quiet: on a closed issue, a document's delete or
// restore rewriting the resolution of an ask the close left closed, which was closed before the
// event and stays closed after it). While a release rolls, a process of the build before this one
// does not know that mark: when it publishes such an ask.resolved from the outbox, it marks the
// envelope `quiet: false` (envelope) and sends the event to the ask's followers, and the stored
// `notify` false still wakes no route, claimant or author. The event's own actor is skipped, and a
// follower whose own mention of a new comment delivers it is left to that mention
// (decidePostIntentCopy); a follower whose mention failed gets this copy instead. Only the reply's
// creation is left to the mention; its edit, delete, resolution and reopening reach every follower.
// A topic the route already reaches is not added twice.
func addFollowerRoutes(event model.Event, look lookup, d *destinations) error {
	var askID string
	switch event.Type {
	case "ask.answered", "ask.edited", "ask.handed_back", "ask.resolved":
		if ask, _ := model.AskOf(event); !events.Quiet(event) {
			askID = ask.ID
		}
	case "comment.created", "comment.resolved", "comment.reopened", "comment.edited", "comment.deleted":
		comment, _ := commentOf(event)
		askID = textOf(comment.AskID)
	}
	if askID == "" {
		return nil
	}
	followers, err := look.followers(askID)
	if err != nil {
		return err
	}
	var sessionIDs []string
	for _, follower := range followers {
		if event.Actor.SameAs(model.Actor{Kind: "session", ID: follower}) {
			continue
		}
		sessionIDs = append(sessionIDs, follower)
	}
	d.addSessions(sessionIDs, "publish follower route to", model.RecipientReasonFollower)
	return nil
}

// addAnswerParties delivers an answer to each agent and each role its text names, as the answer
// route recorded them on its ask.answered event (model.AskAnsweredEventPayload.NamedTargets): a
// session on its own topic, as a follower is (destinations.addSessions), and a role on its role
// topic, which the batch forwards to the role's holder as it forwards a role route (addRole,
// resolveRoleHolders). Like the follower routes this ignores Notify. A party that is also the
// asker, a follower or the route gets one copy: destinations adds a subject once per event. The
// event's published_destinations record each copy, and a copy that is not sent is sent again
// with the outbox's back-off, as every destination is.
//
// The text is not read again here, so an event that records no party - an answer written before
// the field, an approve-only token's answer, the review route's answer of an approval request, a
// settlement's restored answer and a carried approval - goes where it went before. A route that
// does not parse names nobody, as it would have named nobody in the text: the answer route records
// none such.
func addAnswerParties(event model.Event, d *destinations) {
	for _, target := range namedTargets(event) {
		route, err := model.ParseRoute(target)
		if err != nil {
			continue
		}
		switch route.Kind {
		case "session":
			d.addSessions([]string{route.ID}, "publish answer party route to", model.RecipientReasonAnswerParty)
		case "role":
			d.addRole(route.ID, "publish answer party route to", target, model.RecipientReasonAnswerParty)
		}
	}
}

// addPrimaryDocumentAuthors delivers a person's comment, its edit or its delete, on an issue
// with no route and no session claimant (takesPrimaryAuthors) to every session the issue's
// primary document credits, each on its own topic: a session that writes an issue's spec
// without a claim still hears the comments on it. A person's question to the issue's agents
// reaches them alike, and a change of the issue's requirements and checks whatever the issue's
// routing (recipients.TellsSpecCredits). Which thread the comment is in matters for one
// thing alone: a comment in an ask's thread, or a reply, reaches those sessions too, but not a
// session that left the comment's thread (threadLeave), unless a mention of the comment decides
// that session's copy, since leaving a thread stops what its replies owe the writers of the
// issue's spec as much as what they owe its members. The batch reads them for all such events in
// one query (loadLookups, loadPrimaryDocumentAuthors); when that query failed, its error ends the
// event's destinations here. The actor is skipped (recipientFilter), and a session whose own
// mention of the comment delivers it is left to that mention (decidePostIntentCopy).
func addPrimaryDocumentAuthors(event model.Event, routing routing, look lookup, d *destinations) error {
	if !takesPrimaryAuthors(event, routing) {
		return nil
	}
	authors, err := look.primaryDocumentAuthors(*event.IssueKey)
	if err != nil {
		return err
	}
	leave, err := readThreadLeave(event, look, d, func() (mentionOutcomes, error) {
		return mentionOutcomesOf(event, look)
	})
	if err != nil {
		return err
	}
	filter := newRecipientFilter(event)
	var targets []string
	for _, sessionID := range authors {
		if leave.keeps(sessionID) && filter.keep(sessionID) {
			targets = append(targets, sessionID)
		}
	}
	d.addSessions(targets, "publish primary document author route to", model.RecipientReasonCredit)
	return nil
}

// mentionOutcomesOf reads the sessions the comment of an edit names and an attempt of a mention of it
// did not reach, or can still reach (lookup.mentionOutcomes). An edit whose payload names no mention
// can exempt nobody that way, so it asks nothing. Neither does a new comment, whose own intents say
// which sessions its mentions are for (destinations.mentionDecidesCopy), and no other event names a
// mention. A read that failed ends the event's destinations, as every other lookup does.
//
// It is asked once per route that asks it and never per session: the pass that only records the
// ids an event asks for answers no row at all (wanted), so an ask made per session would register
// no id and the resolved pass would find nothing read for it.
func mentionOutcomesOf(event model.Event, look lookup) (mentionOutcomes, error) {
	comment, _ := commentOf(event)
	if event.Type != "comment.edited" || len(comment.Mentions) == 0 {
		return mentionOutcomes{}, nil
	}
	return look.mentionOutcomes(comment.ID)
}
