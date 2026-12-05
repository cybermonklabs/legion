package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// OwnerRule names one owner operation a request may make: a read or a write that sees what the
// request's caller cannot, through AsOwner, AsOwnerIn or QueueAsOwner, or a statement that calls
// one of OwnerLookups. Each route of the API declares the rules its handler may run (the API's
// routeDecl.OwnerRules and routeRow.OwnerRules), and the request's context carries them
// (WithOwnerRules): each operation checks its rule against them before it runs, and fails with
// ErrOwnerRuleNotNamed where they do not name it.
type OwnerRule string

// The rules of the reads and writes a request makes as the owner through AsOwner, AsOwnerIn and
// QueueAsOwner, each with its reason: what it reads or writes as the owner and why the request
// role cannot. A function that serves two rules takes the rule from its caller as a parameter of
// type OwnerRule.
const (
	// OwnerIssueAncestors is the cycle and depth rules' read of an issue's ancestors
	// (refs.IssueAncestors).
	OwnerIssueAncestors OwnerRule = "issue-ancestors"
	// OwnerIssueDescendants is the cycle and depth rules' read of an issue's descendants
	// (refs.IssueDescendantRows).
	OwnerIssueDescendants OwnerRule = "issue-descendants"
	// OwnerParentDepth is the depth rule's read of the chain a parent link would make (api's
	// refuseParentTooDeep).
	OwnerParentDepth OwnerRule = "parent-depth"
	// OwnerWaitPath is the wait-path walk and writeBlockedBy's cycle walk (api's assertNoWaitPath).
	OwnerWaitPath OwnerRule = "wait-path"
	// OwnerOpenForeignChildren is refuseOpenForeignChildren's read of every open foreign child,
	// which its refusal reads (api).
	OwnerOpenForeignChildren OwnerRule = "open-foreign-children"
	// OwnerParentStatusConflict is parentStatusConflictOf's read of the issues a status write
	// judges (api).
	OwnerParentStatusConflict OwnerRule = "parent-status-conflict"
	// OwnerOpenChildrenOfAClose is openChildrenOfAClose's read of the open children of an issue a
	// write closes (api).
	OwnerOpenChildrenOfAClose OwnerRule = "open-children-of-a-close"
	// OwnerStatusCascade is the status change's cascade filter (api's planStatusChangeUnderLocks).
	OwnerStatusCascade OwnerRule = "status-cascade"
	// OwnerProjectOf is the projectOf* resolvers of withinProjectScope, which answer a hidden target
	// as a missing one (api's ownerProject), and the one-statement read of a write whose project its
	// body names (api's projectVisibility).
	OwnerProjectOf OwnerRule = "project-of"
	// OwnerSessionTie is the session ties written inside a request (access.TieSession).
	OwnerSessionTie OwnerRule = "session-tie"
	// OwnerReachedProjects is the reached projects written inside a request (RecordReachedProjects).
	OwnerReachedProjects OwnerRule = "reached-projects"
	// OwnerSessionProject is the project a proven session acted in, recorded by the append of its
	// event (session_projects, events' queueSessionProject): an event can carry a proven session
	// other than the request's own (a restored plan version's carried plan review), whose rows the
	// writer may not see, so the not-exists read and the insert run as the owner inside the write
	// phase; the statement returns no row the request reads.
	OwnerSessionProject OwnerRule = "session-project"
	// OwnerDocumentRemoval is the document removal's refusal over citations and what points at the
	// document (api's artifactIsUntouched, refs.DocumentIsCited).
	OwnerDocumentRemoval OwnerRule = "document-removal"
	// OwnerParentEvent is a child's event on a parent the caller does not see (child.status on its
	// parent, child.removed on its old parent; a hidden new parent is refused as a missing key, so
	// child.added never reaches one): the hidden parent's bookkeeping of the caller's own write,
	// appended as the owner, answered and published nowhere (api's queueParentEvent, through
	// appendAsOwnerAfterWrites).
	OwnerParentEvent OwnerRule = "parent-event"
	// OwnerPriorityDescent is the priority inheritance's descent: every issue under a written issue
	// that takes its priority from it, in any project, so a write that moves what the issue passes
	// down reaches each of them, seen or not (refs.IssueInheritingDescendantRows).
	OwnerPriorityDescent OwnerRule = "priority-descent"
	// OwnerInheritedPriorityEvent is the issue.updated a priority move appends on a descendant the
	// caller does not see: the descendant read as the owner and its event appended as the owner,
	// the hidden issue's bookkeeping of the caller's own write, answered and published nowhere (api's
	// queueInheritedPriorityEvents, through appendAsOwnerAfterWrites).
	OwnerInheritedPriorityEvent OwnerRule = "inherited-priority-event"
	// OwnerPriorityStanding is the p0 checks' read of the priority an issue resolves to: the walk
	// reads the chain whole, as the walks that decide whether a write makes work P0 do, so a new
	// child under a public child of a private P0 root still needs p0; a key whose project the caller
	// does not see answers as a missing one (api's readIssuePriorityStanding).
	OwnerPriorityStanding OwnerRule = "priority-standing"
	// OwnerSessionSight is a session's sight of an issue's project, judged in a message's
	// transaction where the session is known only there, a person's reply inheriting its thread's
	// session target: the session's ties and the listener record, read as the server and never
	// under the writer's row security (403 SESSION_OUTSIDE_PROJECT; api's
	// refuseSessionOutsideProjectIn).
	OwnerSessionSight OwnerRule = "session-sight"
	// OwnerNamedSessionNode is the graph node of a session the caller's own write names (a
	// follower, a message's or a mention's recipient), which the caller may not see while a project
	// is private: bookkeeping of the caller's write, answered and published nowhere (asks.Follow,
	// api's appendEventStating).
	OwnerNamedSessionNode OwnerRule = "named-session-node"
	// OwnerReferenceRows is the reference rows a write derives from its own text - its citations'
	// insert and delete, their stamp with its event, their excerpts and excerpt clear, and a removed
	// document's delete - written as the owner inside the request's transaction, since refs' policy
	// passes a row only where the viewer sees both ends: a write never fails because of what its
	// text cites, and a citation edited out leaves no row behind for the cited object's viewers; no
	// statement returns a row, and the writer reads its references through the policy (refs'
	// Replacement.Queue, queueStamp, QueueRecordExcerpts, ClearExcerpts and ForgetDocument).
	OwnerReferenceRows OwnerRule = "reference-rows"
	// OwnerBareKeyExistence is the bare-key existence read of a write's text (refs.Reader.Issues ->
	// resolveIssueExistenceAsOwner): read as the owner on every path so a bare issue key derives the
	// same reference rows on a request transaction as on ReindexOwed and RebuildAll, matching the
	// dispatch:// form; CountedChanges stays under the request role and refs' policy hides any row
	// whose far end the viewer cannot see, so the write's answer and later reads are identical for a
	// hidden key and a nonexistent key.
	OwnerBareKeyExistence OwnerRule = "bare-key-existence"
	// OwnerCitedTuples is the tuples of a block's mentions and pointers a write derives from its own
	// text (graphstore.UncausedTuple.Cited), asserted or retracted, appended as the owner in a
	// statement of their own inside the request's write phase, the write's other facts staying
	// under the request role, since graph_tuples' policy refuses a tuple to a node the writer does
	// not see or no row holds; and the retraction of a stale document's links its version no longer
	// holds (graphstore.UnheldLinks), which reads them itself in the statement that retracts them;
	// neither returns a row the request reads (graphstore's queueAppend).
	OwnerCitedTuples OwnerRule = "cited-tuples"
	// OwnerActorFacts is the facts a write states of the party it is made in the name of
	// (graphstore.UncausedTuple.ToActor), written as the owner inside the request's write phase, the
	// write's other facts and its rows staying under the request role: the person who answered an
	// ask a settle writes, that person's node, written, stated and moved onto the settle's cause, and
	// the answered_by and decided_by tuples to them, asserted or retracted, since an answer is given
	// in its person's name, who need not be the writer - the approval carry answers an open approval
	// request in its approver's name inside the upload of whoever restored the approved text; and the
	// session the route's actor check accepted, which a shared-token request names in its body and no
	// viewer but its own sees while a project is private (access.SessionClause): its node and its
	// owner's where a credential proved one, the authored_by and alias_of of what its write makes
	// (graphstore.PlanAuthored, graphstore.QueueAuthored), and its follow of an ask it writes in, its
	// node and its followed_by, asserted or retracted (asks' followsAsActor); graph_nodes' and
	// graph_tuples' policies refuse a party the writer does not see; the ends are the row the same
	// transaction writes and the accepted actor or the person of the answer the settle writes or of
	// the one its node holds, and no statement returns a row the request reads (graphstore's
	// QueueNodes, queueAppend and QueueAuthored, asks' queueActorFollowerNode and queueFollowedBy).
	OwnerActorFacts OwnerRule = "actor-facts"
	// OwnerDeliverySession is the record of the session a delivery attempt's stored row names,
	// written as the owner inside the request's write phase, as a fact of the party a write is made
	// in the name of is (graphstore.UncausedTuple.ToActor): the node of the session a settle of the
	// caller's own send reached (graphstore.QueueReached), and, for an answer that flips an attempt
	// to sent, the node of the session that attempt names and the delivered_to from the item it
	// carried to that session (api's queueAnsweredDelivery); the session is the one the stored
	// attempt names, never one the caller's body names; while a project is private a session nothing
	// ties to a project is seen by no viewer but its own (access.SessionClause), so graph_nodes'
	// policy refused its node to the request that reached it and to its own answer under the shared
	// token, and graph_tuples' policy the delivered_to; neither statement returns a row the request
	// reads (graphstore.QueueSessionRecorded).
	OwnerDeliverySession OwnerRule = "delivery-session"
	// OwnerGroupMembership is the membership of a session group of the session the route's actor
	// check accepted, which puts itself in a group or takes itself out (delivery's insertMembers and
	// deleteMembers): its own record of its own write, whose ends are that session and the group the
	// same transaction writes, written as the owner, since delivery_session_group_members' policy
	// refuses a session no viewer but its own sees while a project is private
	// (access.SessionClause); every other member the request names is written under the request role
	// and refused where the caller does not see it; a session group belongs to no project, so no
	// group is hidden from the writer; the groups a request reads are unchanged, and neither
	// statement returns a row the request reads.
	OwnerGroupMembership OwnerRule = "group-membership"
	// OwnerGroupMembershipRead is the read of that one membership where a group write decides on it
	// (delivery's holdsActor and refuseHeldSessions): whether the group the write edits holds the
	// session the route's actor check accepted, which says what a removal takes out, whether the edit
	// leaves the group empty and what an add changes, and whether another group holds that session,
	// which refuses its add 409 SESSION_IN_GROUP before the members' primary key would; the policy
	// hides that membership from its own request while a project is private, so without the read a
	// session could not take itself out of a group or rename a group that holds only itself, and its
	// add to a second group answered 500. Those reads read rows of the actor's own session alone.
	// delivery's refuseUnseenMembers reads, under this rule too, whether the group a rename, an edit
	// or a delete writes holds a session the writer's request does not read, a boolean alone, so the
	// write is refused 409 SESSION_GROUP_HOLDS_UNSEEN rather than change the membership of a session
	// its writer may not see. Every other member is read under the request role, and the group the
	// write answers is read under the request role.
	OwnerGroupMembershipRead OwnerRule = "group-membership-read"
	// OwnerActorSessionTitle is the title of the session the route's actor check accepted, where a
	// group write's title rule decides on it (delivery's actorTitle): the rule refuses a group name
	// that is the title of a session the population names outside the group, and session_titles'
	// policy hides that session's own title from its own request while a project is private
	// (access.SessionClause), so without the read the session could take itself out of a group named
	// its title, or name a group it is not in by its title, and answer 2xx where every project
	// public answers 409 SESSION_GROUP_NAME_IS_SESSION_TITLE; it reads that one session's row, keyed
	// by the actor's id alone, and the population and every other session's title are read under
	// the request role.
	OwnerActorSessionTitle OwnerRule = "actor-session-title"
	// OwnerProjectCreatedEvent is the project.created event of the project a create makes (api's
	// createProjectFrom): the create's own record of its own write, whose project the request made,
	// which the viewer's list, read before the project existed, does not name, so events' policy
	// refused a limited member, whose viewer is never open, the event of her own new project and her
	// create answered 404; it appends that one event as the owner, the project's row having passed
	// projects' arm of a project its writer owns, and every other statement of the create runs under
	// the request role.
	OwnerProjectCreatedEvent OwnerRule = "project-created-event"
	// OwnerSearchRecords is the search records route's reader rule (searchRecordSeenSQL): the page
	// of search_records, the check of its after and the opened hits of the page's
	// records, whose rule reads the projects the reader does not see - a private project a record's
	// filters name, and every project of the deployment for a record whose search named more
	// projects than it keeps - which the policy of projects hides from the request role, while the
	// policy of search_records passes a record to the request role only for the viewer who made it;
	// each statement binds the request's viewer and returns only the records that rule passes for
	// it, and the opened hits only of those records (api's searchRecordsReach, pageOfSearchRecords
	// and readSearchRecordItems).
	OwnerSearchRecords OwnerRule = "search-records"
	// OwnerPrivateBucket is the private-projects bucket's values (envoy_private_projects) computed
	// on an access write, settle or reconcile (access's BucketWrite.rewrite, Bucket.settle and
	// ReconcilePrivateBucket): each closing or private project's value and limited-members are read
	// from every project, access list and person, hidden ones included, so a request's transaction
	// running as dispatch_app under its caller's viewer still names every person who sees each
	// closing or private project and every project each limited member sees.
	OwnerPrivateBucket OwnerRule = "private-bucket"
	// OwnerSharedSlackChannel is the shared Slack channel refusal (access's
	// refuseSharedSlackChannel): reads every closing or private project's Slack channels as the
	// owner so a channel listed by a project the caller's viewer hides is still refused, naming
	// that project only where the caller's viewer sees it.
	OwnerSharedSlackChannel OwnerRule = "shared-slack-channel"
	// OwnerAccessGroupWrite is an access group write's sweep of every access list that names the
	// group, hidden lists included (api's writeAccessGroup): a group's owner can change or delete
	// the group even when another owner's private project lists it.
	OwnerAccessGroupWrite OwnerRule = "access-group-write"
	// OwnerMemberKindChange is a member kind change's read of every project and group the target
	// member owns or can lose (api's putMember): an admin changes a person's kind even across
	// private projects the admin cannot see, and refusals name only projects and groups the admin
	// sees.
	OwnerMemberKindChange OwnerRule = "member-kind-change"
	// OwnerClaimedSessionHidden is the one test an owner section keyed on a session the request
	// only claims takes before it runs (ClaimedSessionHidden over ClaimedSessionHiddenSQL): whether
	// the session a shared-token or personal-token request names in its body is hidden from the
	// request's viewer by a session_projects pair, its listener record or an unfilled marker; it
	// reads that session's ties and returns one boolean.
	OwnerClaimedSessionHidden OwnerRule = "claimed-session-hidden"
	// OwnerLinkedReadsOwed is the merge window's read an issue write owes for each pull request
	// whose link it changes (delivery.Attributor.QueueLinkedReads): a row of pull_request_link_reads
	// holding only the repository and number of a link the caller wrote, inserted or renewed as the
	// owner so the table's policy does not refuse a link whose repository or head the caller does
	// not see; it returns no row the request reads.
	OwnerLinkedReadsOwed OwnerRule = "linked-reads-owed"
	// OwnerUnparkLinkedRead is the unpark of the merge window's parked read of the pull request a
	// results read's head write stores under its caller's viewer (delivery's
	// writeHeadAttributionAndLinkRead): the row of pull_request_link_reads is keyed by the
	// repository in lower case while the pull request's rule matches the head's spelling, so the
	// policy hides the row from a viewer who reads the head by its issue alone; it returns no row
	// the request reads.
	OwnerUnparkLinkedRead OwnerRule = "unpark-linked-read"
	// OwnerOweWindowReads is the merge window's read a results read's head write owes for an
	// attribution the links overtook (delivery.Attributor.oweWindowReads): a row of
	// pull_request_link_reads holding only the repository and number of the pull request the write
	// stored under its caller's viewer, written as the owner so the policy does not refuse a viewer
	// who reads the head by its issue alone; it returns no row the request reads.
	OwnerOweWindowReads OwnerRule = "owe-window-reads"
	// OwnerStampRefusedWindowHead is the stamp of a head row whose read GitHub refused and the
	// merge window's read it owes in one statement (delivery's stampRefusedWindowHead): the owed
	// read is keyed by the repository's canonical name, which a viewer who sees a former name need
	// not see, so the policy would refuse the row and the stamp with it; it returns no row the
	// request reads.
	OwnerStampRefusedWindowHead OwnerRule = "stamp-refused-window-head"
	// OwnerLinkedHeadsUnread is the mark an issue write leaves after its commit on the head rows of
	// the pull requests whose links it changed (delivery.Attributor.LeaveLinkedHeadsUnread): it
	// clears checked_at on the open or merged head rows of those pull requests as the owner so the
	// delivery reconcile reads again a head row the caller does not see; it returns no row the
	// request reads.
	OwnerLinkedHeadsUnread OwnerRule = "linked-heads-unread"
)

// OwnerAsOfShadows is the as-of shadows' reads of an item's history: asof.Bind puts the shadows in
// front of each statement it binds under a request's cut, and they call the lookups of OwnerLookups
// that OwnerLookup.Shadow marks. A route that answers at a past time (as_of kind asOfAnswers) names
// it, and it names each of those lookups wherever a statement calls one.
const OwnerAsOfShadows OwnerRule = "as-of-shadows"

// The rules of the owner lookups (OwnerLookups), one for each, its value the lookup's name: a
// statement that calls dispatch_<name>( makes the operation its rule names.
const (
	// The as-of shadows' lookups of migration 20261129182417_owner_lookups.
	OwnerLookupIssueStateAt              OwnerRule = "dispatch_issue_state_at"
	OwnerLookupIssueClaimAt              OwnerRule = "dispatch_issue_claim_at"
	OwnerLookupIssueChangedAt            OwnerRule = "dispatch_issue_changed_at"
	OwnerLookupIssueActivitySeqAt        OwnerRule = "dispatch_issue_activity_seq_at"
	OwnerLookupProjectIssuesCreatedAfter OwnerRule = "dispatch_project_issues_created_after"
	OwnerLookupProjectLastSeqAt          OwnerRule = "dispatch_project_last_seq_at"
	OwnerLookupProjectDefaultAssigneeAt  OwnerRule = "dispatch_project_default_assignee_at"
	OwnerLookupProjectSettingsAt         OwnerRule = "dispatch_project_settings_at"
	OwnerLookupAskStateAt                OwnerRule = "dispatch_ask_state_at"
	OwnerLookupAskStateAfter             OwnerRule = "dispatch_ask_state_after"
	OwnerLookupAskHandedBackAt           OwnerRule = "dispatch_ask_handed_back_at"
	OwnerLookupAskOpenedBySessionAt      OwnerRule = "dispatch_ask_opened_by_session_at"
	OwnerLookupAskFollowsAt              OwnerRule = "dispatch_ask_follows_at"
	OwnerLookupCommentCreatedAt          OwnerRule = "dispatch_comment_created_at"
	OwnerLookupCommentStateAt            OwnerRule = "dispatch_comment_state_at"
	OwnerLookupCommentStateAfter         OwnerRule = "dispatch_comment_state_after"
	OwnerLookupCommentRewriteAfter       OwnerRule = "dispatch_comment_rewrite_after"
	OwnerLookupCommentRewritesAt         OwnerRule = "dispatch_comment_rewrites_at"
	OwnerLookupMessageStateAt            OwnerRule = "dispatch_message_state_at"
	OwnerLookupMessageRewriteAfter       OwnerRule = "dispatch_message_rewrite_after"
	OwnerLookupMessageRewritesAt         OwnerRule = "dispatch_message_rewrites_at"
	OwnerLookupCommentDeliveryAt         OwnerRule = "dispatch_comment_delivery_at"
	OwnerLookupMessageDeliveryAt         OwnerRule = "dispatch_message_delivery_at"
	OwnerLookupArtifactRenamedAfter      OwnerRule = "dispatch_artifact_renamed_after"
	OwnerLookupArtifactLastSeqAt         OwnerRule = "dispatch_artifact_last_seq_at"

	// The request reads of migration 20261129182417_owner_lookups.
	OwnerLookupIssueBacklogMove           OwnerRule = "dispatch_issue_backlog_move"
	OwnerLookupDocumentBlockAnchors       OwnerRule = "dispatch_document_block_anchors"
	OwnerLookupSessionAsks                OwnerRule = "dispatch_session_asks"
	OwnerLookupOwnerWindows               OwnerRule = "dispatch_owner_windows"
	OwnerLookupPullRequestHeadsAtCommit   OwnerRule = "dispatch_pull_request_heads_at_commit"
	OwnerLookupPullRequestHeadOf          OwnerRule = "dispatch_pull_request_head_of"
	OwnerLookupPullRequestHeadsMergedFrom OwnerRule = "dispatch_pull_request_heads_merged_from"
	OwnerLookupIssueLinksAtURL            OwnerRule = "dispatch_issue_links_at_url"
	OwnerLookupSessionLastEvent           OwnerRule = "dispatch_session_last_event"
	OwnerLookupPersonAnswerEvents         OwnerRule = "dispatch_person_answer_events"
	OwnerLookupPersonAskReplies           OwnerRule = "dispatch_person_ask_replies"
	OwnerLookupPersonDirectRoots          OwnerRule = "dispatch_person_direct_roots"

	// The search candidates of migration 20261129015910_search_candidates.
	OwnerLookupIssueMatches        OwnerRule = "dispatch_issue_matches"
	OwnerLookupCommentMatches      OwnerRule = "dispatch_comment_matches"
	OwnerLookupAskMatches          OwnerRule = "dispatch_ask_matches"
	OwnerLookupIssueMessageMatches OwnerRule = "dispatch_issue_message_matches"
	OwnerLookupDocumentMatches     OwnerRule = "dispatch_document_matches"
	OwnerLookupTextVersionMatches  OwnerRule = "dispatch_text_version_matches"
	OwnerLookupOpenApprovalAsks    OwnerRule = "dispatch_open_approval_asks"
	OwnerLookupPersonWordsTo       OwnerRule = "dispatch_person_words_to"
	OwnerLookupPersonWordsToAtCut  OwnerRule = "dispatch_person_words_to_at_cut"
	OwnerLookupAskAnsweredEvents   OwnerRule = "dispatch_ask_answered_events"

	// The two lookups request statements name beside those migrations' (migrations
	// 20261129170856_ask_edit_events and 20261129165558_block_refs_by_source).
	OwnerLookupAskEditEvents     OwnerRule = "dispatch_ask_edit_events"
	OwnerLookupBlockRefsBySource OwnerRule = "dispatch_block_refs_by_source"

	// The two arms of the graph_edges view (migration 20261129152640_graph_edges_leakproof_arms),
	// which refs.BacklinkCounts' document arms call by name as the view does.
	OwnerLookupDocumentAnchoredAsks     OwnerRule = "dispatch_document_anchored_asks"
	OwnerLookupDocumentAnchoredComments OwnerRule = "dispatch_document_anchored_comments"
)

// ownerRulesKey is the context key WithOwnerRules stores a request's owner rules under.
type ownerRulesKey struct{}

// ownerRules is the owner operations a request may make, and the route (or the layer of its chain)
// that named them, which ErrOwnerRuleNotNamed's error names.
type ownerRules struct {
	route string
	rules []OwnerRule
}

// WithOwnerRules returns ctx carrying rules, the owner operations route may make: route is the
// mounted route that declares them ("GET /api/v2/issues/{key}"), or the layer of a route's chain
// that makes owner operations of its own. Under ctx, AsOwner, each arm of AsOwnerIn, the owner
// sections of a WriteBatch and each statement the request pool sends that calls a lookup of
// OwnerLookups check their rule against rules, and fail with ErrOwnerRuleNotNamed where rules do not
// name it, an empty rules naming none. A context that carries no rules at all is the server's own
// work, and none of them checks anything there. A context derived from ctx carries the same rules,
// detached request work (context.WithoutCancel) among it.
func WithOwnerRules(ctx context.Context, route string, rules []OwnerRule) context.Context {
	return context.WithValue(ctx, ownerRulesKey{}, &ownerRules{route: route, rules: rules})
}

// ErrOwnerRuleNotNamed is an owner operation that the rules its request's context carries
// (WithOwnerRules) do not name: it fails before it runs, and before any statement of it is sent.
// The error it is wrapped in names the rule and the route.
var ErrOwnerRuleNotNamed = errors.New("store: an owner operation its route's declaration does not name")

// ownerRuleNotNamed is ErrOwnerRuleNotNamed for one rule of one route.
type ownerRuleNotNamed struct {
	rule  OwnerRule
	route string
}

func (e *ownerRuleNotNamed) Error() string {
	return fmt.Sprintf("store: %s makes the owner operation %q, which its declaration's owner rules do not name: %v",
		e.route, string(e.rule), ErrOwnerRuleNotNamed)
}

func (e *ownerRuleNotNamed) Unwrap() error { return ErrOwnerRuleNotNamed }

// names reports whether rules name rule.
func (r *ownerRules) names(rule OwnerRule) bool {
	return slices.Contains(r.rules, rule)
}

// checkOwnerRule answers ErrOwnerRuleNotNamed where ctx carries owner rules that do not name rule,
// and nil where they name it or ctx carries none.
func checkOwnerRule(ctx context.Context, rule OwnerRule) error {
	named, ok := ctx.Value(ownerRulesKey{}).(*ownerRules)
	if !ok || named.names(rule) {
		return nil
	}
	return &ownerRuleNotNamed{rule: rule, route: named.route}
}

// ownerLookupsByName is OwnerLookups by name, which checkOwnerLookups reads.
var ownerLookupsByName = func() map[string]OwnerLookup {
	byName := make(map[string]OwnerLookup, len(OwnerLookups))
	for _, lookup := range OwnerLookups {
		byName[string(lookup.Rule)] = lookup
	}
	return byName
}()

// ownerLookupPrefix is how the name of every lookup of OwnerLookups begins.
const ownerLookupPrefix = "dispatch_"

// ownerLookupNameMax is the longest name checkOwnerLookups folds to look up: longer than every
// lookup's, and kept on the stack.
const ownerLookupNameMax = 64

// checkQueuedOwnerLookups is checkOwnerLookups of each statement queued, in order, answering the
// first refusal: a batch, or a pipeline's statements, is checked whole before any of it is sent.
func checkQueuedOwnerLookups(ctx context.Context, queued []*pgx.QueuedQuery) error {
	for _, statement := range queued {
		if err := checkOwnerLookups(ctx, statement.SQL); err != nil {
			return err
		}
	}
	return nil
}

// checkOwnerLookups answers ErrOwnerRuleNotNamed for the first call in sql of a lookup of
// OwnerLookups that the owner rules ctx carries do not name: the lookup's own rule, or, for one of
// the as-of shadows' lookups, OwnerAsOfShadows. It answers nil where they name every lookup sql
// calls, and at once, reading nothing, where ctx carries no rules (the server's own work). The
// request pool asks it of each statement it sends under a viewer, as written or as asof.Bind bound
// it, before the statement is sent (sendPipeline, checkedTx).
//
// It reads sql once and allocates nothing: for each '(' it reads the identifier before it, past
// white space and a closing quote, and, where that identifier starts dispatch_ in any case and at
// an identifier's start, folds it to lower case on the stack and looks it up by name. So a call
// is found whatever its case, schema-qualified or quoted, as PostgreSQL resolves it.
func checkOwnerLookups(ctx context.Context, sql string) error {
	named, ok := ctx.Value(ownerRulesKey{}).(*ownerRules)
	if !ok {
		return nil
	}
	for at := 0; at < len(sql); {
		open := strings.IndexByte(sql[at:], '(')
		if open < 0 {
			return nil
		}
		open += at
		at = open + 1
		end := open
		for end > 0 && (sql[end-1] == ' ' || sql[end-1] == '\t' || sql[end-1] == '\n' || sql[end-1] == '\r') {
			end--
		}
		if end > 0 && sql[end-1] == '"' {
			end--
		}
		start := end
		for start > 0 && identifierByte(sql[start-1]) {
			start--
		}
		if end-start < len(ownerLookupPrefix) || end-start > ownerLookupNameMax || !strings.EqualFold(sql[start:start+len(ownerLookupPrefix)], ownerLookupPrefix) {
			continue
		}
		var folded [ownerLookupNameMax]byte
		for index := start; index < end; index++ {
			c := sql[index]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			folded[index-start] = c
		}
		lookup, isLookup := ownerLookupsByName[string(folded[:end-start])]
		if !isLookup || named.names(lookup.Rule) || (lookup.Shadow && named.names(OwnerAsOfShadows)) {
			continue
		}
		return &ownerRuleNotNamed{rule: lookup.Rule, route: named.route}
	}
	return nil
}

// identifierByte reports whether c is a byte of an unquoted SQL identifier as the lookups are
// named: an ASCII letter, a digit or an underscore.
func identifierByte(c byte) bool {
	return c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}
