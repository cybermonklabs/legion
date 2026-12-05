package store

// The SECURITY DEFINER functions of schema public, by their names in pg_proc, each in exactly one
// of three classes, with the reason it is there (TestEverySecurityDefinerFunctionIsClassed). Such a
// function runs as the role that owns it, the login that owns the tables, so the rows it reads pass
// no policy of the request role: what limits its answer is the policy or the statement that calls
// it.

// SecurityDefiner is one SECURITY DEFINER function of a class that names no owner operation: its
// name in pg_proc, and why it is in its class.
type SecurityDefiner struct {
	Name   string
	Reason string
}

// RowSecurityRules are the functions the row-security policies call, directly or through another
// function: the parts of a policy's rule. Every statement of the request role meets them through
// the policies, so they are the rule itself, and no route names them as an owner operation.
var RowSecurityRules = []SecurityDefiner{
	{"dispatch_artifact_row_visible", "artifacts' policy: a document by its issue, its project or its conversation's party (access.DocumentClause)"},
	{"dispatch_artifact_visible", "the policies of the tables keyed by a document (artifact_versions, document_blocks, block_refs, doc_snapshots and their kin): the document's own rule"},
	{"dispatch_ask_visible", "the policies of the tables keyed by an ask (ask_blocks, ask_followers, user_ask_snooze and their kin): the ask's own rule"},
	{"dispatch_broadcast_visible", "broadcasts' policy (access.BroadcastClause)"},
	{"dispatch_check_result_visible", "check_result_retractions' policy: the check result's issue"},
	{"dispatch_comment_visible", "the policies of the tables keyed by a comment (comment_blocks, comment_deliveries, comment_mentions, post_body_history and their kin): the comment's own rule"},
	{"dispatch_embedding_visible", "embeddings' policy: the item or the document its kind names"},
	{"dispatch_embedding_window_visible", "embedding_window_states' policy: the owner its kind names"},
	{"dispatch_event_row_visible", "events' policy: an event by its project, issue or document, or by its session's content (access.SessionContentClause)"},
	{"dispatch_event_visible", "the policies of the tables keyed by an event (project_access_changes, outbox_role_copy_expiries, outbox_role_undelivered_notes): the event's own rule"},
	{"dispatch_going_request_id_visible", "the policies of going_events and going_request_posts: the going request they name"},
	{"dispatch_going_request_visible", "going_requests' policy: the project rule, and a question of no project by its own author alone"},
	{"dispatch_issue_or_document_visible", "the policies of asks, comments and comment_watermarks: the issue where issue_key is set, else the document"},
	{"dispatch_issue_or_repo_visible", "the policies of pull_request_heads and delivery_pull_requests: the issue the row names, else the repository rule"},
	{"dispatch_issue_visible", "the policies of the tables keyed by an issue (check_results, handoffs, issue_links, issue_role_holders and their kin): the issue's project"},
	{"dispatch_message_id_visible", "the policies of the tables keyed by a message (message_blocks, message_deliveries, post_body_history and their kin): the message's own rule"},
	{"dispatch_message_row_visible", "messages' policy: a message on an issue by its issue, one on no issue through dispatch_message_visible"},
	{"dispatch_message_visible", "a message on no issue by its conversation's parties, which dispatch_message_row_visible calls for messages' policy"},
	{"dispatch_node_visible", "graph_nodes' policy: a node by its kind (refs' node scopes)"},
	{"dispatch_party_visible", "the parties rule (access.PartyClause), which dispatch_artifact_row_visible, dispatch_message_visible and dispatch_node_visible call"},
	{"dispatch_priority_tuple_visible", "priority_tuples' policy: the issues of both its ends"},
	{"dispatch_pull_request_visible", "the policies of pull_request_texts and pull_request_reads_owed: the rule of the pull request's stored head, else its repository's"},
	{"dispatch_ref_visible", "refs' policy: both ends of a reference"},
	{"dispatch_repo_visible", "the repository rule of the delivery tables' policies (delivery_runs, deploys, commit_holds and their kin)"},
	{"dispatch_role_visible", "the role rule (access.RoleClause), which dispatch_node_visible calls for a role's node"},
	{"dispatch_search_record_id_visible", "search_opened_hits' policy: the search record it names"},
	{"dispatch_search_record_visible", "search_records' policy: the projects a record's filters name, and the viewer who made it"},
	{"dispatch_sees_project", "the project rule, which every policy but projects' calls, directly or through another rule"},
	{"dispatch_session_content_visible", "the session content rule (access.SessionContentClause), which dispatch_event_row_visible and dispatch_party_visible call"},
	{"dispatch_session_visible", "the session rule (access.SessionClause) of the policies of the tables keyed by a session (session_owners, session_projects, user_agent_state and their kin)"},
	{"dispatch_tuple_end_visible", "graph_tuples' policy: the node each end names, through dispatch_node_visible"},
	{"dispatch_viewer_sees_every_project", "the search coverage counts' policies (search_coverage_project_counts, search_coverage_project_deltas): whether the viewer sees every project, for their row of no project"},
	{"dispatch_workflow_node_visible", "workflow_nodes' policy: the issue the node is part of"},
	{"dispatch_workflow_tuple_visible", "workflow_tuples' policy: its from node, through dispatch_workflow_node_visible"},
	{"session_clause_visible", "access.SessionClause's body, which dispatch_session_visible calls"},
	{"session_content_visible", "access.SessionContentClause's body, which dispatch_session_content_visible, dispatch_event_row_visible and dispatch_party_visible call"},
}

// OwnerLookup is one owner lookup: a function a statement calls, dispatch_<name>(...), to read rows
// its caller may not see. Rule is its owner rule, whose value is its name; Shadow is whether it is
// one of the as-of shadows' reads, which OwnerAsOfShadows names as well; Reason is what it reads,
// and for which statement.
type OwnerLookup struct {
	Rule   OwnerRule
	Shadow bool
	Reason string
}

// OwnerLookups are the functions a request's statement calls to read rows its caller may not see:
// the 37 of migration 20261129182417_owner_lookups, 25 of them the as-of shadows' readers of an
// item's history at a cut and 12 request reads, the 10 search candidates of migration
// 20261129015910_search_candidates, the two lookups request statements name beside them, and the
// two arms of the graph_edges view, which a request statement names as well. Each is an owner
// operation, which a statement names by calling dispatch_<name>(, and which the request pool
// refuses (ErrOwnerRuleNotNamed) in a statement whose route does not name it (checkOwnerLookups).
var OwnerLookups = []OwnerLookup{
	{OwnerLookupIssueStateAt, true, "the issues shadow (asof/shadows_issues.go): the newest whole-issue event of the issue at the cut"},
	{OwnerLookupIssueClaimAt, true, "the issues shadow: the newest claim or release of the issue at the cut, and its claim"},
	{OwnerLookupIssueChangedAt, true, "the issues shadow: the latest created_at of the issue's events at the cut"},
	{OwnerLookupIssueActivitySeqAt, true, "the issues shadow: the newest seq of the issue's events at the cut that are no whole-issue events"},
	{OwnerLookupProjectIssuesCreatedAfter, true, "the projects shadow (asof/shadows_settings.go): how many issues of the project were created after the cut"},
	{OwnerLookupProjectLastSeqAt, true, "the projects shadow: the newest seq of the project's own events at the cut"},
	{OwnerLookupProjectDefaultAssigneeAt, true, "the projects shadow: the project's default assignee at the cut"},
	{OwnerLookupProjectSettingsAt, true, "the projects shadow: the payload of the project's newest create or update at the cut"},
	{OwnerLookupAskStateAt, true, "the asks shadow (asof/shadows_asks.go): the ask's newest state event at the cut"},
	{OwnerLookupAskStateAfter, true, "the asks shadow: the ask's first state event after the cut"},
	{OwnerLookupAskHandedBackAt, true, "the asks shadow: the ask's newest ask.handed_back at the cut"},
	{OwnerLookupAskOpenedBySessionAt, true, "the asks shadow: the ask's ask.opened at the cut that a session wrote"},
	{OwnerLookupAskFollowsAt, true, "the asks shadow: the ask's follows and unfollows at the cut"},
	{OwnerLookupCommentCreatedAt, true, "the asks shadow: the comment's creating event at the cut"},
	{OwnerLookupCommentStateAt, true, "the comments shadow (asof/shadows_posts.go): the comment's newest state event at the cut"},
	{OwnerLookupCommentStateAfter, true, "the comments shadow: the comment's first state event after the cut"},
	{OwnerLookupCommentRewriteAfter, true, "the comments shadow: the comment's first edit or delete after the cut"},
	{OwnerLookupCommentRewritesAt, true, "the comments shadow: how many edits and deletes of the comment began by the cut"},
	{OwnerLookupMessageStateAt, true, "the messages shadow (asof/shadows_posts.go): the message's newest state event at the cut"},
	{OwnerLookupMessageRewriteAfter, true, "the messages shadow: the message's first edit or delete after the cut"},
	{OwnerLookupMessageRewritesAt, true, "the messages shadow: how many edits and deletes of the message began by the cut"},
	{OwnerLookupCommentDeliveryAt, true, "the comment deliveries shadow: the newest receipt at the cut of one attempt of a comment's mention"},
	{OwnerLookupMessageDeliveryAt, true, "the message deliveries shadow: the newest receipt at the cut of one attempt of a message"},
	{OwnerLookupArtifactRenamedAfter, true, "the documents shadow (asof/shadows_documents.go): the name the document's first rename after the cut replaced"},
	{OwnerLookupArtifactLastSeqAt, true, "the documents shadow: the newest seq of the document's own events at the cut"},

	{OwnerLookupIssueBacklogMove, false, "the newest move of an issue the statement read into a parked status, and who moved it: the priorities read's backlog fault and the issue listing's ?moved=true (api's backlogMoveLateral)"},
	{OwnerLookupDocumentBlockAnchors, false, "the comments and asks anchored to the blocks of a document the statement read: a document's block reference counts (api's blockReferences)"},
	{OwnerLookupSessionAsks, false, "the asks of the sessions the request names that the caller sees: the agents list's open ask counts and the ask lists' author session (api's agentOpenAskCounts, listOpenAsks, listAsksV2)"},
	{OwnerLookupOwnerWindows, false, "the embeddings windows of a document or an item the caller read or writes (refs' BlockEmbeddingStates and windowsStatement)"},
	{OwnerLookupPullRequestHeadsAtCommit, false, "the stored heads of a repository at one commit of a result the caller read (delivery's HeadStoredAt)"},
	{OwnerLookupPullRequestHeadOf, false, "the stored head of one pull request an issue's links or a head the caller read names (delivery's linkedHeadJoin, MergedPullRequestOf)"},
	{OwnerLookupPullRequestHeadsMergedFrom, false, "the stored merged heads of a repository from one branch of a merge the caller read (delivery's LandingOf)"},
	{OwnerLookupIssueLinksAtURL, false, "the external links at the spellings of a pull request's URL or of a GitHub issue its text cites (delivery's attributionCandidates)"},
	{OwnerLookupSessionLastEvent, false, "a session's newest event that events' policy passes: the agents list's last activity and the known sessions (api's agentLastActivityQuery, knownSessionsStatement)"},
	{OwnerLookupPersonAnswerEvents, false, "the answers a person wrote that events' policy passes (api's readMyAnswers)"},
	{OwnerLookupPersonAskReplies, false, "the replies on asks a person wrote that comments' policy passes (api's readMyAnswers)"},
	{OwnerLookupPersonDirectRoots, false, "the direct messages a person sent to a session that messages' policy passes: a person's agent replies (api's unreadDirectRepliesCTE, myAgentRootFilter)"},
	{OwnerLookupIssueMatches, false, "the search candidates: the issues whose search matches a query, by issues' own rule (api's search, related terms and duplicates)"},
	{OwnerLookupCommentMatches, false, "the search candidates: the comments whose search matches a query, by comments' own rule (api's search and related terms)"},
	{OwnerLookupAskMatches, false, "the search candidates: the asks whose search matches a query, by asks' own rule (api's search and related terms)"},
	{OwnerLookupIssueMessageMatches, false, "the search candidates: the messages on an issue whose search matches a query, by messages' own rule (api's search and related terms)"},
	{OwnerLookupDocumentMatches, false, "the search candidates: the documents whose latest version matches a query, by artifacts' own rule (api's search, its read at a cut, related terms and duplicates)"},
	{OwnerLookupTextVersionMatches, false, "the search candidates: the keyword table's versions that match a query and began by a cut, by their project (api's search at a cut)"},
	{OwnerLookupOpenApprovalAsks, false, "the search candidates: the open approval requests naming any of a list of documents, by asks' own rule (api's reviews)"},
	{OwnerLookupPersonWordsTo, false, "the search candidates: the events a person wrote to a session's topic, by events' own rule (sessionanswers)"},
	{OwnerLookupPersonWordsToAtCut, false, "the search candidates: those events created by a cut too (sessionanswers' read at a past time)"},
	{OwnerLookupAskAnsweredEvents, false, "the answers of a list of asks the statement's own events name (sessionanswers, api's asks)"},
	{OwnerLookupAskEditEvents, false, "the edits of an ask the statement read, migration 20261129170856 (refs' loadAskNodes, api's Inbox reads)"},
	{OwnerLookupBlockRefsBySource, false, "the block links of a document to a target a mention edge the statement read names, migration 20261129165558 (refs' heldByABlock)"},
	{OwnerLookupDocumentAnchoredAsks, false, "the asks anchored to a document, an arm of the graph_edges view (migration 20261129152640), which the view calls and refs.BacklinkCounts' document arm calls by name: it answers ask ids, which the view and that statement read again under the reader's row security"},
	{OwnerLookupDocumentAnchoredComments, false, "the comments anchored to a document, an arm of the graph_edges view (migration 20261129152640), which the view calls and refs.BacklinkCounts' document arm calls by name: it answers comment ids, which the view and that statement read again under the reader's row security"},
}

// OwnerMachinery are the functions no request statement calls by name, so no route names them and
// the request pool's check of a statement's text cannot see them: the trigger functions, and the
// functions only triggers and the server's own work call.
var OwnerMachinery = []SecurityDefiner{
	{"events_session_title", "a trigger function of events: the title of the session an event names, a row of another scope"},
	{"projects_session_projects_swept", "a trigger function of projects: sweeps every session's pairs of a deleted project"},
	{"record_project_made_private", "a trigger function of projects: records the reached projects of sessions the writer does not see"},
	{"search_coverage_count_embeddings", "a trigger function of embeddings: counts the search coverage of every project"},
	{"search_coverage_count_rows", "a trigger function of the counted tables: counts the search coverage of every project"},
	{"search_coverage_issue_classes", "a trigger function of search_coverage_issues: counts the search coverage of every project"},
	{"sync_route_roster_session_projects", "a trigger function of route_roster: records reached projects of sessions the writer does not see"},
	{"user_threads_record", "called by triggers alone: a reply moves every other participant's row of user_threads"},
	{"search_coverage_issue_refresh", "called by the search coverage triggers and by the embed queue on the system pool, the server's own work"},
	{"delivery_change_log", "called by the delivery tables' triggers alone (20261202234015_limited_member_own_writes): writes the change log's one row of the write that fired it, and reads no row"},
	{"priority_members_recompute", "called by the deferred constraint triggers on issues and priority_tuples alone (20261203101735_row_security_priority_members): recomputes stored priority membership over every issue and tuple as the owner, writes only priority_members and returns nothing"},
}
