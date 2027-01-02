package outbox

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

// eventThread names the comment thread a comment event belongs to, for the read of who left it
// (readThreadLeave): a reply's reply_to, which the read climbs to the thread's root; and the
// event's own comment where that comment is no reply - an edit, a delete, a resolution or a
// reopening of the comment that heads a thread. A comment in an ask's thread names none, since an
// ask's thread is its followers' (addFollowerRoutes), and so does a new comment that heads a
// thread, which nobody can have left yet.
func eventThread(event model.Event) string {
	comment, _ := commentOf(event)
	return recipients.EventThread(event.Type, recipients.Payload{
		ID: comment.ID, AskID: textOf(comment.AskID), ReplyTo: textOf(comment.ReplyTo),
	})
}

type threadLeave struct {
	left     map[string]bool
	mentions mentionOutcomes
	// dests is the destination build the leave was read for, whose mention rule says whether a
	// mention of the comment decides a session's copy (destinations.keepsForMention). It is
	// nil only on the zero value, an event of no thread, which leaves nobody out.
	dests *destinations
}

func (leave threadLeave) keeps(sessionID string) bool {
	if !leave.left[sessionID] {
		return true
	}
	return leave.dests.keepsForMention(leave.mentions, sessionID)
}

// readThreadLeave reads who left the thread of event (eventThread) through the batch's read of
// the leaves of its threads (loadThreadLeaves), which reads no document credit, so a credit no
// read can take fails no route that does not read it, and the outcomes of the mentions that keep
// such a session, through outcomes, which the caller shares with any other rule of its route that
// reads them, so they are read once per route. Each read is asked whatever the
// answer, as the wanted pass requires; an event of no thread asks nothing.
func readThreadLeave(event model.Event, look lookup, d *destinations, outcomes func() (mentionOutcomes, error)) (threadLeave, error) {
	thread := eventThread(event)
	if thread == "" {
		return threadLeave{}, nil
	}
	sessions, err := look.threadLeaves(thread)
	if err != nil {
		return threadLeave{}, err
	}
	mentions, err := outcomes()
	if err != nil {
		return threadLeave{}, err
	}
	leave := threadLeave{left: make(map[string]bool, len(sessions)), mentions: mentions, dests: d}
	for _, sessionID := range sessions {
		leave.left[sessionID] = true
	}
	return leave, nil
}

// addAuthorRoutes delivers a human comment-thread action, or a person's settled edit of a
// document, directly to the involved sessions' own topics, regardless of the issue's route (which
// may point at an entirely different reviewer) and regardless of whether the event's owner is an
// issue or a project document (which has no route at all). Without this, the sessions in a thread
// never learn of the human's reply, resolution, reopening, edit or delete, and the agent that
// wrote a document never learns of a new comment on it or of a person's edit to it.
//
// A reply (reply_to set), its edit and its delete reach every session that wrote a comment in
// the thread, its root and each reply, or follows it, and has not left it, and, where the claim
// below does not leave them out, every
// session the thread's document credits, which the batch reads for all its replies in one query
// (loadLookups, loadCommentRecipients); when that query failed, its error ends the event's
// destinations here. A new comment on a document (no reply_to and no ask_id), its edit and its
// delete reach every session that document credits under that same claim
// (loadDocumentSessionAuthors, whose failed query ends the event's destinations here too); a new
// comment on an issue's conversation names no document and reaches no author. A message reply
// (in_reply_to set), its edit and its delete reach the session that wrote the message it
// answers. A resolution or a reopening reaches the thread root's author only, and not one that
// left the thread (loadRootCommentAuthors), so the reopening a reply makes tells no new session
// twice.
// artifact.human_edited, which the notice sweep appends once a person's quiet window on a document
// ends (docs.sendEditNotice), reaches every session the document its payload's artifact_id names
// credits, read the same way. A person's node.changed reaches the session that wrote each node it
// names (changedNodeAuthors), which its payload carries. Ask threads are not walked here: their asker and repliers are the
// ask's followers (addFollowerRoutes). The event's own actor is skipped (recipientFilter), and a
// session whose own mention of the comment delivers it is left to that mention
// (decidePostIntentCopy); an author whose earlier mention failed or is still being sent is added for
// that mention's attempts to decide (decideUndecidedCopy).
//
// A session the read names as a credit of a document alone is left out where a person's comment,
// its edit or its delete is on an issue a session claims: the credits of a document are
// not a second reason to deliver what the claimant already hears on its own topic. The conditions
// are exactly those under which that claimant was added: both read the one predicate
// (takesClaimantRoute, where the rule is stated) - the event names an issue, its actor is a
// person, routing holds a session claimant, and the event's type is one a claimant is told about
// - so no comment loses every destination. Those credits are the rows of the thread read the
// thread itself does not name (threadRecipient.fromThread) and the whole of a document's credits
// under a comment at the head of a thread anchored on it. The read is made all the same, so a
// credit read that failed still ends the event's destinations and backs it off.
//
// A session that left the thread (recipients.Leaves, threadLeave) is left out of a reply,
// its edit and its delete, of the edit and the delete of the thread's first comment, and of the
// thread's resolution and reopening, whatever it wrote there or the thread's document credits it
// for, except where a mention of the comment decides its copy, the same exemption the claim's
// left-out credits take: a mention is a delivery of its own, which leaving a thread does not stop.
//
// Kept whatever the claim: a comment on a project document, which names no issue; a comment on an
// issue a person claims, which leaves routing.claimant empty; a comment on an unclaimed issue,
// routed or not; a session that wrote in the thread and did not leave it, which keeps the
// person's later replies; a session a mention of the comment decides the copy for - for an edit,
// one whose mention of the comment failed or is still being sent (mentionOutcomesOf), and for a
// comment event with delivery intents, one an intent names (destinations.mentionDecidesCopy); and artifact.human_edited, a
// person's edit of the document itself.
func addAuthorRoutes(event model.Event, routing routing, look lookup, d *destinations) error {
	filter := newRecipientFilter(event)
	// claimed is whether the claimant of this event's issue was added above (addClaimantRoute),
	// which is where the credits of a document are left out, and mentions the sessions this
	// comment names and no mention of it reached so far. Both are askTheClaim's to decide, and only the
	// two arms that read credits ask it: no other event type leaves a session out.
	var claimed bool
	var mentions mentionOutcomes
	type authorTarget struct{ sessionID, reason string }
	var targets []authorTarget
	consider := func(sessionID, reason string) {
		if filter.keep(sessionID) {
			targets = append(targets, authorTarget{sessionID: sessionID, reason: reason})
		}
	}
	considerLoaded := func(author model.Actor, found bool, err error) error {
		if err != nil {
			return err
		}
		if found && author.Kind == "session" {
			consider(author.ID, model.RecipientReasonAuthor)
		}
		return nil
	}
	// readMentions reads, once for the event whichever rule asks first, the one thing that
	// keeps a session a rule would otherwise leave out and that is not in the destination build
	// already (mentionOutcomesOf): the claim's left-out credits ask it (askTheClaim), and so does
	// a session that left the thread (readThreadLeave), which share the one read.
	var mentionsRead bool
	readMentions := func() (mentionOutcomes, error) {
		if !mentionsRead {
			outcomes, err := mentionOutcomesOf(event, look)
			if err != nil {
				return mentionOutcomes{}, err
			}
			mentions, mentionsRead = outcomes, true
		}
		return mentions, nil
	}
	// askTheClaim decides, once for the arm that asks it, whether this event leaves the credits
	// of a document out, and, where it does, reads the sessions that exempts
	// (readMentions).
	askTheClaim := func() error {
		claimed = takesClaimantRoute(event, routing.claimant)
		if !claimed {
			return nil
		}
		_, err := readMentions()
		return err
	}
	// considerCredit adds a session a document credits, unless the claim leaves it out and no
	// mention of the comment decides its copy (destinations.keepsForMention).
	considerCredit := func(sessionID string) {
		if claimed && !d.keepsForMention(mentions, sessionID) {
			return
		}
		consider(sessionID, model.RecipientReasonCredit)
	}
	// addEach hands every session of a read's answer to add: a document's credits under a comment
	// go to considerCredit, which the claim can leave out, and the same read's answer for a
	// person's edit of the document itself goes to consider, which it cannot.
	addEach := func(sessionIDs []string, add func(string)) {
		for _, sessionID := range sessionIDs {
			add(sessionID)
		}
	}

	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		comment, _ := commentOf(event)
		switch replyTo := textOf(comment.ReplyTo); {
		case textOf(comment.AskID) != "":
			// An ask's thread reaches the ask's followers (addFollowerRoutes).
		case replyTo != "":
			recipients, err := look.commentRecipients(replyTo)
			if err != nil {
				return err
			}
			if err := askTheClaim(); err != nil {
				return err
			}
			leave, err := readThreadLeave(event, look, d, readMentions)
			if err != nil {
				return err
			}
			// A session that left the thread is reached by a mention of it alone: it is kept
			// only where a mention of this comment decides its copy, which the mention rule then
			// leaves to the mention or sends behind it (threadLeave). A member of the
			// comment's thread keeps the copy whatever the issue's claim is; a session the
			// thread's document credits alone is considerCredit's (loadCommentRecipients,
			// threadRecipient).
			for _, recipient := range recipients {
				switch {
				case !leave.keeps(recipient.sessionID):
				case recipient.fromThread:
					// A session that left the thread is kept here only for a mention of it that
					// failed or is still out, so its copy does not say it follows.
					if !leave.left[recipient.sessionID] {
						if d.followers == nil {
							d.followers = map[string]bool{}
						}
						d.followers[recipient.sessionID] = true
					}
					consider(recipient.sessionID, model.RecipientReasonAuthor)
				default:
					considerCredit(recipient.sessionID)
				}
			}
		default:
			if document := commentedDocument(event); document != "" {
				credited, err := look.documentAuthors(document)
				if err != nil {
					return err
				}
				if err := askTheClaim(); err != nil {
					return err
				}
				// An edit or a delete of a comment that heads a thread is that thread's, so a
				// credit of its document that left the thread is left out of it as of a reply
				// (readThreadLeave); a new comment heads a thread nobody has left.
				leave, err := readThreadLeave(event, look, d, readMentions)
				if err != nil {
					return err
				}
				addEach(credited, func(sessionID string) {
					if leave.keeps(sessionID) {
						considerCredit(sessionID)
					}
				})
			}
		}
	case "comment.resolved", "comment.reopened":
		// New threads persist a reply's reply_to as the thread root. Walking from the comment
		// still finds the root for legacy nested rows. A root author that left the thread hears
		// neither (threadLeave).
		if comment, _ := commentOf(event); comment.ID != "" {
			leave, err := readThreadLeave(event, look, d, readMentions)
			if err != nil {
				return err
			}
			author, found, err := look.rootCommentAuthor(comment.ID)
			if err != nil {
				return err
			}
			if found && author.Kind == "session" && leave.keeps(author.ID) {
				consider(author.ID, model.RecipientReasonAuthor)
			}
		}
	case "message.created", "message.answered", "message.edited", "message.deleted":
		message, _ := messageOf(event)
		if inReplyTo := textOf(message.InReplyTo); inReplyTo != "" {
			if err := considerLoaded(look.messageAuthor(inReplyTo)); err != nil {
				return err
			}
		}
	case "subscription.removed", "ask.follower_added", "ask.follower_removed",
		"thread.follower_added", "thread.follower_removed":
		// The target is the unsubscribed, added, or removed session itself, carried directly
		// in the payload — there is no thread or ask to walk to find it.
		if sessionID := followerSession(event); sessionID != "" {
			consider(sessionID, model.RecipientReasonAuthor)
		}
	case model.NodeChangedEventType:
		if !event.Notify {
			break
		}
		for _, author := range changedNodeAuthors(event) {
			consider(author, model.RecipientReasonAuthor)
		}
	case "artifact.human_edited":
		if edit, err := model.ArtifactHumanEdited.Payload(event); err == nil && edit.ArtifactID != "" {
			authors, err := look.documentAuthors(edit.ArtifactID)
			if err != nil {
				return err
			}
			addEach(authors, func(sessionID string) { consider(sessionID, model.RecipientReasonCredit) })
		}
	default:
		return nil
	}

	for _, chosen := range targets {
		d.addDirectSession(chosen.sessionID, "publish author route to", chosen.sessionID, chosen.reason)
	}
	return nil
}

// commentedDocument names the artifact a top-level comment is on: its anchor's for a comment on a
// passage (of an issue's document or a project artifact), otherwise the event's own artifact for a
// comment on a whole project artifact. The author lookup decides whether that artifact is a document.
func commentedDocument(event model.Event) string {
	document := ""
	if comment, ok := commentOf(event); ok && comment.Anchor != nil {
		document = comment.Anchor.ArtifactID
	}
	if document == "" && event.ArtifactID != nil {
		document = *event.ArtifactID
	}
	return document
}

// changedNodeAuthors is the session that wrote each requirement and check a node.changed names,
// each once. The author of a question or a post the write moved hears nothing of the move
// (model.ChangedNode.MovesPost).
func changedNodeAuthors(event model.Event) []string {
	changed, err := model.NodeChanged.Payload(event)
	if err != nil {
		return nil
	}
	var sessions []string
	for _, node := range changed.Nodes {
		if node.MovesPost() {
			continue
		}
		if session := node.Author.ActingSession(); session != "" && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	return sessions
}

func namedTargets(event model.Event) []string {
	if event.Type != model.AskAnswered.Type() {
		return nil
	}
	answered, err := model.AskAnswered.Payload(event)
	if err != nil {
		return nil
	}
	return answered.NamedTargets
}
