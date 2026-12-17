package store

// RowSecurityClass is one class of row security, slice 1a's grouping of the tables of schema public
// by the rows their policies will hold. Every class but RowSecurityNone has row security enabled, not
// forced, and three policies (migrations/*_row_security_<table>.up.sql): viewer, for all commands to
// dispatch_app, the role every request runs as from slice 1c; other_roles, for all commands to
// public, which admits every statement that is not the request role's (`not
// dispatch_request_role()`), so the owner and the release before read and write as they did; and
// limited_reader, a restrictive select policy to dispatch_row_limited, the role the read login is a
// member of. viewer calls its class's wrapper dispatch_rule_<letter> (or its table's own,
// RowSecurityTable.Rule), and limited_reader dispatch_limited_rule_<letter>; every wrapper's body is
// `select true` (migrations/20261216193502_viewer_functions.up.sql), so in this slice every policy
// admits every row and no answer changes.
//
// A class's flip slice alters its tables' viewer policies, one table per migration, to a check on
// the stored key the key slice before it adds: project_key = any(the viewer's projects), the owner
// form for a row of no project, the link form for a row naming a second project; and it drops the
// wrappers its tables no longer call (RowSecurityWrapperDrops). RowSecurityNone has no policy and
// row security off: a table none of whose rows names a project's row.
type RowSecurityClass string

// The classes, each named by its letters, with the flip slice that gives its tables their stored-key
// policy. Until then each admits every row.
const (
	// RowSecurityProject (P): a project's own rows, keyed by the project column they hold (slice 2).
	RowSecurityProject RowSecurityClass = "P"
	// RowSecurityIssue (I): rows an issue owns, keyed by their issue's project (slice 2;
	// pull_request_heads slice 8).
	RowSecurityIssue RowSecurityClass = "I"
	// RowSecurityTwoIssues (L): links between two issues, keyed by the source issue's project with the
	// target's project as a link key (slice 2).
	RowSecurityTwoIssues RowSecurityClass = "L"
	// RowSecurityIssueOrDocument (O): asks, comments and their kin, owned by an issue or by a document
	// (slice 5).
	RowSecurityIssueOrDocument RowSecurityClass = "O"
	// RowSecurityDocuments (A): documents, keyed by their project, or owned by the session of a
	// conversation file (slice 4).
	RowSecurityDocuments RowSecurityClass = "A"
	// RowSecurityThroughDocument (D): rows a document owns, keyed by their document's key (slice 4).
	RowSecurityThroughDocument RowSecurityClass = "D"
	// RowSecurityThroughComment (C): rows a comment owns, keyed by their comment's key (slice 5).
	RowSecurityThroughComment RowSecurityClass = "C"
	// RowSecurityThroughAsk (K): rows an ask owns, keyed by their ask's key (slice 5).
	RowSecurityThroughAsk RowSecurityClass = "K"
	// RowSecurityMessages (M): messages, keyed by their issue's project or owned by their parties
	// (slice 6).
	RowSecurityMessages RowSecurityClass = "M"
	// RowSecurityThroughMessage (MC): rows a message owns, keyed by their message's key (slice 6).
	RowSecurityThroughMessage RowSecurityClass = "MC"
	// RowSecurityCommentOrMessage (PB): rows of a comment or a message, keyed by that post's key
	// (slice 6).
	RowSecurityCommentOrMessage RowSecurityClass = "PB"
	// RowSecurityEvents (E): events, keyed by their subject's project or owned by a session or the
	// deployment (slice 3).
	RowSecurityEvents RowSecurityClass = "E"
	// RowSecurityThroughEvent (EC): rows an event owns, keyed by their event's key (slice 3).
	RowSecurityThroughEvent RowSecurityClass = "EC"
	// RowSecurityGraphNodes (G): graph nodes, keyed by their item's project or owned by their parties
	// (slice 9).
	RowSecurityGraphNodes RowSecurityClass = "G"
	// RowSecurityGraphTuples (GT): graph tuples, keyed by their source node with the target's project
	// as a link key (slice 9).
	RowSecurityGraphTuples RowSecurityClass = "GT"
	// RowSecurityReferences (R): references, keyed by their source item with the target's project as a
	// link key (slice 9).
	RowSecurityReferences RowSecurityClass = "R"
	// RowSecurityWorkflow (WF): workflow nodes and tuples, keyed by their issue's project (slice 9).
	RowSecurityWorkflow RowSecurityClass = "WF"
	// RowSecurityPriorities (PR): priorities, the deployment's, with each tuple's issue as a link key
	// (slice 9).
	RowSecurityPriorities RowSecurityClass = "PR"
	// RowSecurityGoingRequests (GR): rows a going request owns, keyed by its project (slice 10).
	RowSecurityGoingRequests RowSecurityClass = "GR"
	// RowSecurityCheckResults (CR): rows a check result owns, keyed by its two issues' projects
	// (slice 2).
	RowSecurityCheckResults RowSecurityClass = "CR"
	// RowSecurityEmbeddings (EM): embeddings and meaning vectors, keyed by their item's project
	// (slice 10).
	RowSecurityEmbeddings RowSecurityClass = "EM"
	// RowSecurityBroadcasts (B): broadcasts, owned by their sender, with their target sessions'
	// projects as link keys (slice 6).
	RowSecurityBroadcasts RowSecurityClass = "B"
	// RowSecuritySessions (S): a session's rows, keyed by the session's project or owned by the
	// session (slice 6; session_projects and session_reached_projects are dropped by slice rm2).
	RowSecuritySessions RowSecurityClass = "S"
	// RowSecurityListenerAnswer (RR): the listener's answer, the deployment's (slice 6;
	// route_roster_session_projects is dropped by slice rm2).
	RowSecurityListenerAnswer RowSecurityClass = "RR"
	// RowSecurityRepositories (R-repo): repository and pull-request rows, keyed by the project that
	// owns their repository or by their pull request's issue (slice 8; three tables are dropped by
	// slice rm3).
	RowSecurityRepositories RowSecurityClass = "R-repo"
	// RowSecuritySearchRecords (SR): a search's record, held to main's search-record rule over stored
	// columns (slice 10).
	RowSecuritySearchRecords RowSecurityClass = "SR"
	// RowSecurityThroughSearchRecord (SH): rows a search record owns, keyed by it (slice 10).
	RowSecurityThroughSearchRecord RowSecurityClass = "SH"
	// RowSecurityFastPath (FP): rows computed over every issue, keyed by their own issue's project
	// (slice 2).
	RowSecurityFastPath RowSecurityClass = "FP"
	// RowSecurityWithheld (W): rows of projects that the request role reads and writes as it does on
	// main: row security on, not forced, the three policies, and the wrappers dispatch_rule_w() and
	// dispatch_limited_rule_w(), which take no column. Its viewer policy never changes; slice 11 makes
	// its limited wrapper refuse every row, which hides the table from the read login.
	RowSecurityWithheld RowSecurityClass = "W"
	// RowSecurityNoPrivilege (X): rows of every project that only the system pool and owner-run
	// sections touch, on which dispatch_app holds no privilege once slice 10's revokes land. The three
	// policies as class W has them, with dispatch_rule_x() and dispatch_limited_rule_x().
	RowSecurityNoPrivilege RowSecurityClass = "X"
	// RowSecurityNone (N): no policy; row security stays off. Only a table none of whose rows names
	// a project's row, so the read login reads every row of it from slice 11 too.
	RowSecurityNone RowSecurityClass = "N"
)

// RowSecurityTable is one table's class, why it is in that class, and the rule its policies call:
// Rule is the wrapper's suffix where the table's own predicate differs from its class's, empty
// where the class's wrapper holds it, and Args is the columns its policies pass to that wrapper,
// as the migration writes them, empty where the wrapper takes none.
type RowSecurityTable struct {
	Class  RowSecurityClass
	Reason string
	Rule   string
	Args   string
}

// RowSecurityClassLetters is each class's wrapper suffix: a table of class C whose Rule is empty
// has the policies dispatch_rule_<letter> and dispatch_limited_rule_<letter>.
var RowSecurityClassLetters = map[RowSecurityClass]string{
	RowSecurityDocuments:           "a",
	RowSecurityBroadcasts:          "b",
	RowSecurityThroughComment:      "c",
	RowSecurityCheckResults:        "cr",
	RowSecurityThroughDocument:     "d",
	RowSecurityEvents:              "e",
	RowSecurityThroughEvent:        "ec",
	RowSecurityEmbeddings:          "em",
	RowSecurityFastPath:            "fp",
	RowSecurityGraphNodes:          "g",
	RowSecurityGoingRequests:       "gr",
	RowSecurityGraphTuples:         "gt",
	RowSecurityIssue:               "i",
	RowSecurityThroughAsk:          "k",
	RowSecurityTwoIssues:           "l",
	RowSecurityMessages:            "m",
	RowSecurityThroughMessage:      "mc",
	RowSecurityIssueOrDocument:     "o",
	RowSecurityProject:             "p",
	RowSecurityCommentOrMessage:    "pb",
	RowSecurityPriorities:          "pr",
	RowSecurityReferences:          "r",
	RowSecurityRepositories:        "r_repo",
	RowSecurityListenerAnswer:      "rr",
	RowSecuritySessions:            "s",
	RowSecurityThroughSearchRecord: "sh",
	RowSecuritySearchRecords:       "sr",
	RowSecurityWithheld:            "w",
	RowSecurityWorkflow:            "wf",
	RowSecurityNoPrivilege:         "x",
}

// RowSecurityClassLive says whether a class's tables hold their stored-key policy. Every class is
// false in slice 1a, where every policy calls its wrapper and admits every row; the flip slice that
// alters a class's policies sets it true and records each table's predicate in
// RowSecurityLivePolicies, which TestEachTableHoldsItsSlicesPolicy holds the catalog to.
var RowSecurityClassLive = map[RowSecurityClass]bool{
	RowSecurityDocuments:           false,
	RowSecurityBroadcasts:          false,
	RowSecurityThroughComment:      false,
	RowSecurityCheckResults:        false,
	RowSecurityThroughDocument:     false,
	RowSecurityEvents:              false,
	RowSecurityThroughEvent:        false,
	RowSecurityEmbeddings:          false,
	RowSecurityFastPath:            false,
	RowSecurityGraphNodes:          false,
	RowSecurityGoingRequests:       false,
	RowSecurityGraphTuples:         false,
	RowSecurityIssue:               false,
	RowSecurityThroughAsk:          false,
	RowSecurityTwoIssues:           false,
	RowSecurityMessages:            false,
	RowSecurityThroughMessage:      false,
	RowSecurityIssueOrDocument:     false,
	RowSecurityProject:             false,
	RowSecurityCommentOrMessage:    false,
	RowSecurityPriorities:          false,
	RowSecurityReferences:          false,
	RowSecurityRepositories:        false,
	RowSecurityListenerAnswer:      false,
	RowSecuritySessions:            false,
	RowSecurityThroughSearchRecord: false,
	RowSecuritySearchRecords:       false,
	RowSecurityWithheld:            false,
	RowSecurityWorkflow:            false,
	RowSecurityNoPrivilege:         false,
}

const (
	// RequestRole is the role every request runs as from slice 1c, and the one role the viewer
	// policy of every classed table names.
	RequestRole = "dispatch_app"
	// LimitedReaderRole is the role the read login (legion-dispatch-read@theorem-agent-infra.iam)
	// is a member of, which holds no privilege and owns nothing: the restrictive limited_reader
	// policy that names it is the only thing that hides a row from that login
	// (theorem-labs/agent-infra legion/README.md, "The policy role").
	LimitedReaderRole = "dispatch_row_limited"
)

// ReadLoginHelpers is every owner-run (security definer) function of schema public that PUBLIC,
// and so the read login, may run. It is empty, and no slice adds to it: slice 1a makes no owner-run
// function, and each later one revokes EXECUTE from PUBLIC and grants it to dispatch_app
// (cmd/dispatch/README.md, "Database migrations"). TestNoOwnerRunFunctionIsOpenToTheReadLogin
// holds the catalog to it.
var ReadLoginHelpers = []string{}

// RowSecurityRuleOf answers the two wrapper names a table's policies call, and whether the table
// is classed and carries policies at all (a class-N table carries none).
func RowSecurityRuleOf(table string) (rule, limited string, ok bool) {
	classed, ok := RowSecurityClasses[table]
	if !ok || classed.Class == RowSecurityNone {
		return "", "", false
	}
	suffix := classed.Rule
	if suffix == "" {
		suffix = RowSecurityClassLetters[classed.Class]
	}
	if suffix == "" {
		return "", "", false
	}
	return "dispatch_rule_" + suffix, "dispatch_limited_rule_" + suffix, true
}

// RowSecurityLivePolicies is, for each table whose viewer policy holds its stored-key predicate
// (RowSecurityLive), that predicate as Postgres prints it back (pg_get_expr), which
// TestEachTableHoldsItsSlicesPolicy compares with the catalog's as normalizedPredicate prints both.
var RowSecurityLivePolicies = map[string]string{
	// The owner form, the session owning its own row: a row keyed by a project the viewer sees, or
	// a row of no project to a full member and to the session itself
	// (migrations/20261217062943_row_security_agent_sessions.up.sql).
	"agent_sessions": `((project_key = ANY ((( SELECT dispatch_viewer_projects() AS dispatch_viewer_projects))::text[])) OR ((project_key IS NULL) AND (( SELECT dispatch_viewer_open() AS dispatch_viewer_open) OR (ARRAY[('session:'::text || id)] && (( SELECT dispatch_viewer_parties() AS dispatch_viewer_parties))::text[]))))`,
}

// RowSecurityLiveTables is each table whose viewer policy holds its stored-key predicate while
// its class is not live yet: a table a key slice makes in its keyed form, which no release before
// reads under another rule (agent_sessions, slice 2k). The flip slice that makes its class live
// removes its entry.
var RowSecurityLiveTables = map[string]bool{
	"agent_sessions": true,
}

// RowSecurityLive says whether the viewer policy of table, a table of RowSecurityClasses, holds
// its stored-key predicate: its class is live (RowSecurityClassLive), or it is one of
// RowSecurityLiveTables.
func RowSecurityLive(table string) bool {
	return RowSecurityClassLive[RowSecurityClasses[table].Class] || RowSecurityLiveTables[table]
}

// RowSecurityTableDrops is each classed table a removal slice drops, by the slice that drops it: no
// release reads pull_request_texts (rm1); slice 6 stops reading the three session tables (rm2); slices
// 8m and 8n merge and stop reading the three delivery tables (rm3). A wrapper whose every caller is
// one of these goes in that slice (RowSecurityWrapperDrops).
var RowSecurityTableDrops = map[string]string{
	"merge_bot_staging_prefixes":    "rm3",
	"merge_window_queues":           "rm3",
	"pull_request_deploys":          "rm3",
	"pull_request_texts":            "rm1",
	"route_roster_session_projects": "rm2",
	"session_projects":              "rm2",
	"session_reached_projects":      "rm2",
}

// RowSecurityWrapperDrops is every wrapper slice 1a makes, by name, and the slice that drops it, the
// one that removes the last policy calling it: a class's viewer wrapper in the class's flip slice, but
// dispatch_rule_s and dispatch_rule_rr in slice rm2, which drops session_projects,
// session_reached_projects and route_roster_session_projects; dispatch_rule_r_repo in slice rm3,
// which drops merge_window_queues, merge_bot_staging_prefixes and pull_request_deploys; and
// dispatch_rule_pull_request_texts and dispatch_limited_rule_pull_request_texts in slice rm1, which
// drops their one table. Every other limited wrapper goes in slice 11, after rm1 to rm3. dispatch_rule_w and dispatch_rule_x map to "": the policies of classes W
// and X never change, so no slice drops them. TestEachTableHoldsItsSlicesPolicy holds the catalog's
// wrappers to these names.
var RowSecurityWrapperDrops = map[string]string{
	"dispatch_limited_rule_a":                              "11",
	"dispatch_limited_rule_b":                              "11",
	"dispatch_limited_rule_c":                              "11",
	"dispatch_limited_rule_cr":                             "11",
	"dispatch_limited_rule_d":                              "11",
	"dispatch_limited_rule_definitions":                    "11",
	"dispatch_limited_rule_delivery_changes":               "11",
	"dispatch_limited_rule_delivery_pull_requests":         "11",
	"dispatch_limited_rule_e":                              "11",
	"dispatch_limited_rule_ec":                             "11",
	"dispatch_limited_rule_em":                             "11",
	"dispatch_limited_rule_embedding_window_states":        "11",
	"dispatch_limited_rule_fp":                             "11",
	"dispatch_limited_rule_g":                              "11",
	"dispatch_limited_rule_going_requests":                 "11",
	"dispatch_limited_rule_gr":                             "11",
	"dispatch_limited_rule_gt":                             "11",
	"dispatch_limited_rule_i":                              "11",
	"dispatch_limited_rule_k":                              "11",
	"dispatch_limited_rule_l":                              "11",
	"dispatch_limited_rule_m":                              "11",
	"dispatch_limited_rule_mc":                             "11",
	"dispatch_limited_rule_o":                              "11",
	"dispatch_limited_rule_p":                              "11",
	"dispatch_limited_rule_pb":                             "11",
	"dispatch_limited_rule_post_body_history":              "11",
	"dispatch_limited_rule_pr":                             "11",
	"dispatch_limited_rule_priority_tuples":                "11",
	"dispatch_limited_rule_projects":                       "11",
	"dispatch_limited_rule_pull_request_attribution_moves": "11",
	"dispatch_limited_rule_pull_request_former_heads":      "11",
	"dispatch_limited_rule_pull_request_heads":             "11",
	"dispatch_limited_rule_pull_request_link_reads":        "11",
	"dispatch_limited_rule_pull_request_reads_owed":        "11",
	"dispatch_limited_rule_pull_request_texts":             "rm1",
	"dispatch_limited_rule_r":                              "11",
	"dispatch_limited_rule_r_repo":                         "11",
	"dispatch_limited_rule_rr":                             "11",
	"dispatch_limited_rule_s":                              "11",
	"dispatch_limited_rule_search_term_queue":              "11",
	"dispatch_limited_rule_sh":                             "11",
	"dispatch_limited_rule_sr":                             "11",
	"dispatch_limited_rule_w":                              "11",
	"dispatch_limited_rule_wf":                             "11",
	"dispatch_limited_rule_word_questions":                 "11",
	"dispatch_limited_rule_workflow_tuples":                "11",
	"dispatch_limited_rule_write_suggestions":              "11",
	"dispatch_limited_rule_x":                              "11",
	"dispatch_rule_a":                                      "4",
	"dispatch_rule_b":                                      "6",
	"dispatch_rule_c":                                      "5",
	"dispatch_rule_cr":                                     "2",
	"dispatch_rule_d":                                      "4",
	"dispatch_rule_definitions":                            "5",
	"dispatch_rule_delivery_changes":                       "8",
	"dispatch_rule_delivery_pull_requests":                 "8",
	"dispatch_rule_e":                                      "3",
	"dispatch_rule_ec":                                     "3",
	"dispatch_rule_em":                                     "10",
	"dispatch_rule_embedding_window_states":                "10",
	"dispatch_rule_fp":                                     "2",
	"dispatch_rule_g":                                      "9",
	"dispatch_rule_going_requests":                         "10",
	"dispatch_rule_gr":                                     "10",
	"dispatch_rule_gt":                                     "9",
	"dispatch_rule_i":                                      "2",
	"dispatch_rule_k":                                      "5",
	"dispatch_rule_l":                                      "2",
	"dispatch_rule_m":                                      "6",
	"dispatch_rule_mc":                                     "6",
	"dispatch_rule_o":                                      "5",
	"dispatch_rule_p":                                      "2",
	"dispatch_rule_pb":                                     "6",
	"dispatch_rule_post_body_history":                      "6",
	"dispatch_rule_pr":                                     "9",
	"dispatch_rule_priority_tuples":                        "9",
	"dispatch_rule_projects":                               "2",
	"dispatch_rule_pull_request_attribution_moves":         "8",
	"dispatch_rule_pull_request_former_heads":              "8",
	"dispatch_rule_pull_request_heads":                     "8",
	"dispatch_rule_pull_request_link_reads":                "8",
	"dispatch_rule_pull_request_reads_owed":                "8",
	"dispatch_rule_pull_request_texts":                     "rm1",
	"dispatch_rule_r":                                      "9",
	"dispatch_rule_r_repo":                                 "rm3",
	"dispatch_rule_rr":                                     "rm2",
	"dispatch_rule_s":                                      "rm2",
	"dispatch_rule_search_term_queue":                      "5",
	"dispatch_rule_sh":                                     "10",
	"dispatch_rule_sr":                                     "10",
	"dispatch_rule_w":                                      "",
	"dispatch_rule_wf":                                     "9",
	"dispatch_rule_word_questions":                         "2",
	"dispatch_rule_workflow_tuples":                        "9",
	"dispatch_rule_write_suggestions":                      "2",
	"dispatch_rule_x":                                      "",
}

// The reasons RowSecurityClasses gives, shared by every table of a class whose row it states no more
// of.
const (
	reasonMachinery    = "machinery or identity, no content of a project"
	reasonMainCoverage = "the deployment-wide search coverage counts, totals over every project; dispatch_app holds no privilege on them " +
		"once slice 10's revokes land, which bring the counters by project in their place"
)

// RowSecurityClasses is the class list: every table of schema public that a migrated database
// holds, each in exactly one class, with its reason and the rule its policies call.
// TestEveryTableIsClassedForRowSecurity holds it against the catalog of a freshly migrated
// database: each table the catalog holds is here and each name here is a table, each table of a
// class but RowSecurityNone has row security on, not forced, and the three policies, each calling
// the wrapper this list names with the columns it names, and each class-N table has row security
// off and no policy. A partition takes its parent's class. A table a later migration adds fails
// that test until it is classed here, with the reason it is in that class, and a migration that
// makes a table classes it (cmd/dispatch/README.md, "Database migrations"). An entry whose reason
// starts with UNREVIEWED is a table no review has classed yet, and the test fails on it.
var RowSecurityClasses = map[string]RowSecurityTable{
	// P: a project's own rows.
	"architecture_snapshots":     {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"architecture_sources":       {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"component_depends":          {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by FK to components (project_key, id) (main)", "", "project_key"},
	"component_facts":            {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"components":                 {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"going_requests":             {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by project (main), plus new owner, parties for '', held by check (project = '') = (owner is not null)", "going_requests", "project, author"},
	"issue_component_members":    {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by new FK (issue_key, project_key) to issues (key, project_key)", "", "project_key"},
	"issue_facts":                {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"issue_filings":              {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"issues":                     {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by FK to projects (main); immutable: no route moves an issue (api/issue_patch.go:747-801)", "", "project_key"},
	"legion_current":             {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by its FK to projects (main)", "", "project"},
	"legion_event_cursors":       {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by its FK to projects (main)", "", "project"},
	"legion_event_parts":         {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by FK to legion_event_cursors (project) (main)", "", "project"},
	"legion_observations":        {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by its FK to projects (main)", "", "project"},
	"legion_reads":               {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by its FK to projects (main)", "", "project"},
	"legion_settings":            {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by its FK to projects (main)", "", "project"},
	"near_copy_checks":           {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"project_access":             {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"project_controllers":        {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"project_rank_orders":        {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"project_role_holder_marks":  {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"projects":                   {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by key (main), held by \u2014", "projects", "key, visibility"},
	"question_project_revisions": {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"related_checks":             {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"repo_projects":              {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main), held by its FK to projects; filled from projects.default_repo and kept by the administrator route (slice 8k)", "", "project"},
	"search_term_stats":          {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"search_term_totals":         {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"search_text_versions":       {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"spec_check_results":         {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"spec_check_run_reads":       {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"spec_sources":               {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"user_threads":               {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main), held by its FK to projects, where main has one", "", "project_key"},
	"word_questions":             {RowSecurityProject, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project (main) as its key, and new owner, parties, held by check num_nonnulls(project, owner) = 1", "word_questions", "project"},

	// I: rows an issue owns.
	"check_results":              {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, target_project_key, not null, held by two FKs to issues (key, project_key); the reader sees both", "", "issue_key"},
	"check_state_serials":        {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"check_state_sets":           {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"check_states":               {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"design_gates":               {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue, project_key) to issues (key, project_key)", "", "issue"},
	"embedding_issue_sources":    {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by trigger alone: main has no FK, so the row may outlive its issue", "", "key"},
	"handoffs":                   {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"issue_components":           {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"issue_external_links":       {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"issue_role_holders":         {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"issue_role_session_holders": {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"issue_sessions":             {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by trigger alone: main has no FK, so the row may outlive its issue", "", "issue_key"},
	"issue_task_progress_rules":  {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by trigger alone: main has no FK, so the row may outlive its issue", "", "issue_key"},
	"pull_request_heads":         {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; new target_project_key, held by trigger (repository and issue); re-derived on a re-attribution and on a repository's re-key", "pull_request_heads", "issue_key, repo"},
	"search_coverage_issues":     {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by trigger alone: main has no FK, so the row may outlive its issue", "", "key"},
	"search_text_versions_spec":  {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by trigger alone: main has no FK, so the row may outlive its issue", "", "id"},
	"user_issue_state":           {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues (key, project_key)", "", "issue_key"},
	"write_suggestions":          {RowSecurityIssue, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null; target_project_key, held by trigger (three kinds of source, any kind of target); the reader sees both", "write_suggestions", "source_ask_id, source_issue_key, source_artifact_id"},

	// L: two issues.
	"issue_links": {RowSecurityTwoIssues, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, target_project_key, not null, held by two FKs to issues (key, project_key); the reader sees both", "", "issue_key, target_key"},

	// O: an issue or a document.
	"asks":                     {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger (two kinds of parent); check num_nonnulls(project_key, owner) = 1", "", "issue_key, artifact_id"},
	"comment_list_marks":       {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger (two kinds of parent); check num_nonnulls(project_key, owner) = 1", "", "issue_key, artifact_id"},
	"comment_watermarks":       {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger (two kinds of parent); check num_nonnulls(project_key, owner) = 1", "", "issue_key, artifact_id"},
	"comments":                 {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger (two kinds of parent); check num_nonnulls(project_key, owner) = 1", "", "issue_key, artifact_id"},
	"definitions":              {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties (project is main's column, kept as the key), held by trigger re-derives it from ask_id or artifact_id; the requesting-person arm stays", "definitions", "person, ask_id, artifact_id"},
	"question_owner_revisions": {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger (two kinds of parent); check num_nonnulls(project_key, owner) = 1", "", "issue_key, artifact_id"},
	"search_term_queue":        {RowSecurityIssueOrDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger (three kinds of owner)", "search_term_queue", "issue_key, artifact_id, kind, item_id"},

	// A: documents.
	"artifacts": {RowSecurityDocuments, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by new subject_project, owner, parties (project_key stays main's, and builds ref_key), held by trigger on insert and on an update of issue_key, project_key or session_id; new FK (issue_key, project_key) to issues; unique artifacts (id, subject_project) for the children's FKs", "", "issue_key, project_key, session_id"},

	// D: rows a document owns.
	"artifact_deletions":          {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"artifact_retirements":        {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"artifact_reviews":            {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"artifact_versions":           {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"block_refs":                  {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, target_project_key, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties and sets the target; the reader sees both", "", "artifact_id"},
	"decision_keeps":              {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_ask_block_authors":       {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_checkpoints":             {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_closed_edit_sources":     {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_conditional_edit_queue":  {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_pending_authors":         {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_retired_clients":         {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_snapshots":               {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"doc_updates":                 {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"document_block_texts":        {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"document_block_versions":     {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"document_blocks":             {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"document_edit_notices":       {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"document_indexed_versions":   {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},
	"document_search":             {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "artifact_id"},
	"question_document_revisions": {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "artifact_id"},
	"question_version_revisions":  {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "artifact_id"},
	"reference_excerpt_freshness": {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "artifact_id"},
	"reference_excerpt_owed":      {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "artifact_id"},
	"user_document_reads":         {RowSecurityThroughDocument, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 4 keys it by project_key, owner, parties, held by FK (artifact_id, project_key) to artifacts (id, subject_project); trigger copies owner, parties", "", "artifact_id"},

	// C: rows a comment owns.
	"comment_block_refs":      {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, target_project_key, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties and sets the target; the reader sees both", "", "comment_id"},
	"comment_block_state":     {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties", "", "comment_id"},
	"comment_block_texts":     {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties", "", "comment_id"},
	"comment_blocks":          {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties", "", "comment_id"},
	"comment_deliveries":      {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties", "", "comment_id"},
	"comment_fallback_copies": {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "comment_id"},
	"comment_mentions":        {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties", "", "comment_id"},
	"comment_thread_follows":  {RowSecurityThroughComment, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (comment_id, project_key) to comments (id, project_key); trigger copies owner, parties", "", "comment_id"},

	// K: rows an ask owns.
	"ask_block_refs":  {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, target_project_key, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties and sets the target; the reader sees both", "", "ask_id"},
	"ask_block_state": {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties", "", "ask_id"},
	"ask_block_texts": {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties", "", "ask_id"},
	"ask_blocks":      {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties", "", "ask_id"},
	"ask_followers":   {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties", "", "ask_id"},
	"ask_rewrites":    {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties", "", "ask_id"},
	"user_ask_snooze": {RowSecurityThroughAsk, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 5 keys it by project_key, owner, parties, held by FK (ask_id, project_key) to asks (id, project_key); trigger copies owner, parties", "", "ask_id"},

	// M: messages.
	"messages": {RowSecurityMessages, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (issue_key, project_key) to issues; trigger for the rest", "", "id, issue_key, author, target, in_reply_to"},

	// MC: rows a message owns.
	"message_block_refs":          {RowSecurityThroughMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, target_project_key, held by FK (message_id, project_key) to messages (id, project_key); trigger copies owner, parties and sets the target; the reader sees both", "", "message_id"},
	"message_block_state":         {RowSecurityThroughMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (message_id, project_key) to messages (id, project_key); trigger copies owner, parties", "", "message_id"},
	"message_blocks":              {RowSecurityThroughMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (message_id, project_key) to messages (id, project_key); trigger copies owner, parties", "", "message_id"},
	"message_deliveries":          {RowSecurityThroughMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (message_id, project_key) to messages (id, project_key); trigger copies owner, parties", "", "message_id"},
	"message_send_request_keys":   {RowSecurityThroughMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "message_id"},
	"user_agent_thread_dismissed": {RowSecurityThroughMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by trigger alone (main has no FK)", "", "message_id"},

	// PB: a comment or a message.
	"kept_delivery_expiries": {RowSecurityCommentOrMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by trigger (two kinds of post)", "", "post_kind, post_id"},
	"post_body_history":      {RowSecurityCommentOrMessage, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by trigger (two kinds of post)", "post_body_history", "comment_id, message_id"},

	// E: events.
	"events": {RowSecurityEvents, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 3 keys it by new subject_project, subject_owner, subject_parties (main's project_key is an owner column, unique with seq), held by trigger (four kinds of owner); check num_nonnulls(subject_project, subject_owner) = 1", "", "project_key, issue_key, artifact_id, type, payload"},

	// EC: rows an event owns.
	"event_write_ids":               {RowSecurityThroughEvent, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 3 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues", "", "event_id"},
	"outbox_role_copy_expiries":     {RowSecurityThroughEvent, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 3 keys it by new project_key, owner, parties, held by trigger alone (main has no FK)", "", "event_id"},
	"outbox_role_undelivered_notes": {RowSecurityThroughEvent, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 3 keys it by new project_key, not null, held by trigger alone (main has no FK)", "", "event_id"},
	"project_access_changes":        {RowSecurityThroughEvent, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 3 keys it by new project_key, not null, held by trigger alone: a unique index on events (id, subject_project) would be a second index over every event for one small table", "", "event_id"},

	// G: graph nodes.
	"graph_nodes": {RowSecurityGraphNodes, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by project_key, parties (main), plus new owner, held by trigger re-derives on insert; check num_nonnulls(project_key, owner) = 1 (slice 9)", "", "kind, id, project_key, parties"},

	// GT: graph tuples.
	"graph_tuples": {RowSecurityGraphTuples, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by new project_key, owner, target_project_key, held by trigger (any node kind); the reader sees both", "", "from_kind, from_id, to_kind, to_id"},

	// R: references.
	"refs": {RowSecurityReferences, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by new project_key, owner, target_project_key, held by trigger (many kinds); the reader sees both", "", "from_kind, from_id, to_kind, to_id"},

	// WF: workflow.
	"workflow_nodes":  {RowSecurityWorkflow, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by project_key, owner, parties, held by trigger on workflow_nodes insert and on a part_of insert into workflow_tuples", "", "kind, id, attributes, made_by"},
	"workflow_tuples": {RowSecurityWorkflow, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by project_key, owner, parties, held by FK (from_kind, from_id, project_key) to workflow_nodes on update cascade; trigger copies owner, parties", "workflow_tuples", "from_kind, from_id"},

	// PR: priorities.
	"priority_nodes":  {RowSecurityPriorities, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by new owner = deployment, held by check owner = 'deployment'", "", ""},
	"priority_tuples": {RowSecurityPriorities, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 9 keys it by new project_key or owner; target_project_key, held by trigger (priority, issue or value end); the reader sees both", "priority_tuples", "from_kind, from_id, to_kind, to_id"},

	// GR: going requests.
	"going_events":        {RowSecurityGoingRequests, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by new project, owner, parties, held by FK (request_id, project) to going_requests (id, project); trigger copies owner, parties", "", "request_id"},
	"going_request_posts": {RowSecurityGoingRequests, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by new project, owner, parties, held by FK (request_id, project) to going_requests (id, project); trigger copies owner, parties", "", "request_id"},

	// CR: check results.
	"check_result_retractions": {RowSecurityCheckResults, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, target_project_key, not null, held by trigger; slice 2 adds the FK (result_id, project_key, target_project_key) to check_results after its guard", "", "result_id"},

	// EM: embeddings and meaning vectors.
	"embedding_window_states": {RowSecurityEmbeddings, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by project_key, owner, parties, held by trigger (four kinds of owner)", "embedding_window_states", "kind, owner_key"},
	"embeddings":              {RowSecurityEmbeddings, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by project_key, owner, parties (project_key is main's, 20261109120000), held by main's write functions, extended to set owner, parties", "", "project_key, kind, id"},
	"meaning_vectors":         {RowSecurityEmbeddings, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by project_key (main), not null, the partition key, held by main's repair on an owner move", "", "project_key, kind, id"},
	"meaning_vectors_default": {RowSecurityEmbeddings, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by as meaning_vectors, held by its parent", "", "project_key, kind, id"},

	// B: broadcasts.
	"broadcasts": {RowSecurityBroadcasts, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, target_project_keys text[], held by trigger on the copies' insert; the reader sees every target", "", "id, author"},

	// S: a session's rows.
	"agent_sessions":                 {RowSecuritySessions, "the session's own row (slice 2k): the one project a proven token holds the session to, or none; made in its stored-key form, the owner form with the session as its row's owner, so store.RowSecurityLiveTables marks its viewer policy live before class S's flip slice 6", "", "id"},
	"delivery_session_group_members": {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},
	"session_owners":                 {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},
	"session_projects":               {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); slice rm2 drops the table", "", "session_id"},
	"session_reached_projects":       {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); slice rm2 drops the table", "", "session_id"},
	"session_titles":                 {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},
	"user_agent_pin":                 {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},
	"user_agent_read":                {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},
	"user_agent_reply_read":          {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},
	"user_agent_state":               {RowSecuritySessions, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by project_key, owner, parties, held by FK (session_id, project_key) to agent_sessions (id, project_key), checked where the key is set; trigger copies owner, parties", "", "session_id"},

	// RR: the listener's answer.
	"route_roster":                  {RowSecurityListenerAnswer, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 6 keys it by new owner = deployment, held by check owner = 'deployment'; its readers filter each session entry by that session's row in Go", "", ""},
	"route_roster_session_projects": {RowSecurityListenerAnswer, "slice 1a's policies admit every row (the class wrapper is select true); slice rm2 drops the table", "", ""},

	// R-repo: repository rows.
	"branch_commits":                 {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"commit_holds":                   {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"commit_pull_reads":              {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"delivery_changes":               {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger", "delivery_changes", "repo"},
	"delivery_pull_requests":         {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key; new deploy_id (from pull_request_deploys), held by trigger (repository and issue); re-derived on a repository's re-key", "delivery_pull_requests", "issue_key, repo"},
	"delivery_run_jobs":              {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by FK (repo, run_id, project_key) to delivery_runs (repo, run_id, project_key) on update cascade; trigger copies owner", "", "repo"},
	"delivery_run_warnings":          {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"delivery_runs":                  {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"deploys":                        {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_groups":               {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_outcomes":             {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "", "repo"},
	"merge_bot_queue_reads":          {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_run_causes":           {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_staging_cancels":      {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_staging_left":         {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "", "repo"},
	"merge_bot_staging_prefixes":     {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); slice rm3 drops the table", "", "repo"},
	"merge_bot_staging_pushes":       {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_stagings":             {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_bot_tells":                {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "", "repo"},
	"merge_bot_tree_checks":          {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger", "", "repo"},
	"merge_window_merge_groups":      {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"merge_window_queues":            {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); slice rm3 drops the table", "", "repo"},
	"merge_window_repositories":      {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner, held by trigger; re-keyed when the repository's owner changes (slice 8's route)", "", "repo"},
	"pull_request_attribution_moves": {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, from_project_key, held by trigger; the reader sees all three", "pull_request_attribution_moves", "repo, from_key, to_key"},
	"pull_request_deploys":           {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); slice rm3 drops the table", "", "repo"},
	"pull_request_former_heads":      {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by FK (repo, number, project_key) to pull_request_heads (repo, number, project_key) on update cascade", "pull_request_former_heads", "repo, number"},
	"pull_request_link_reads":        {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "pull_request_link_reads", "repo, number"},
	"pull_request_reads_owed":        {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "pull_request_reads_owed", "repo, number"},
	"pull_request_reviews":           {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "", "repo"},
	"pull_request_texts":             {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); slice rm1 drops the table", "pull_request_texts", "repo, number"},
	"pull_request_window_checks":     {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "", "repo"},
	"pull_request_window_facts":      {RowSecurityRepositories, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 8 keys it by new project_key or owner; target_project_key, held by trigger, re-derived with its pull request", "", "repo"},

	// SR: search records.
	"search_records": {RowSecuritySearchRecords, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by new target_project_keys text[], projects_truncated boolean, owner, parties, caller_project, held by trigger on insert; a record never changes; the policy is main's rule over these columns, judged when read, and the maker arm", "", "filters, caller_kind, caller_id"},

	// SH: rows a search record owns.
	"search_opened_hits": {RowSecurityThroughSearchRecord, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 10 keys it by owner, parties, target_project_keys, projects_truncated, caller_project, held by trigger alone (a record never changes)", "", "search_id"},

	// FP: rows computed over every issue.
	"issue_resolved":   {RowSecurityFastPath, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by new project_key, not null, held by FK (issue_key, project_key) to issues; inherited priorities stay visible (INFRA-9224)", "", ""},
	"priority_members": {RowSecurityFastPath, "slice 1a's policies admit every row (the class wrapper is select true); flip slice 2 keys it by project_key (main, #7266), not null after validate, held by new FK (issue_key, project_key) to issues; inherited priorities stay visible (INFRA-9224)", "", ""},

	// W: withheld from the read login from slice 11; the request role reads them as it does on main.
	"agent_tokens":                    {RowSecurityWithheld, "the projects a token is held to (projects text[]), private ones among them, so a row names project keys", "", ""},
	"block_grammar_owed":              {RowSecurityWithheld, "the id of the item a worker owes a grammar read of", "", ""},
	"check_states_owed":               {RowSecurityWithheld, "the issue key a check-state read is owed for", "", ""},
	"ci_reconcile_passes":             {RowSecurityWithheld, "a reconcile pass per repository, so a row names a repository", "", ""},
	"delivery_changes_pending":        {RowSecurityWithheld, "the change log's queue of pending change kinds, whose rows name the repositories their changes are of", "", ""},
	"delivery_rank_issue_revisions":   {RowSecurityWithheld, "one row per issue key: the delivery rank's kept revision of it", "", ""},
	"delivery_rank_project_revisions": {RowSecurityWithheld, "one row per project key: the delivery rank's kept revision of it", "", ""},
	"delivery_reconcile_progress":     {RowSecurityWithheld, "a reconcile pass's scope and cursor, which name repositories", "", ""},
	"delivery_session_groups":         {RowSecurityWithheld, "a group's name, which can be a session's title, and the sessions that made it", "", ""},
	"delivery_settings":               {RowSecurityWithheld, "the deploy and excluded repositories of the delivery settings, so a row names repositories", "", ""},
	"doc_compaction_owed":             {RowSecurityWithheld, "the id of the document a worker owes a compaction of", "", ""},
	"doc_settlements_pending":         {RowSecurityWithheld, "the id of the document whose settlement is pending", "", ""},
	"document_search_backfill":        {RowSecurityWithheld, "the fill's cursor: the id of the document it reached", "", ""},
	"dpop_proofs":                     {RowSecurityWithheld, "htu, the request's URL, whose path names issue keys and ids", "", ""},
	"embeddings_project_key_backfill": {RowSecurityWithheld, "the fill's cursor: the embedding kind and id it reached, which name an item", "", ""},
	"github_read_attempts":            {RowSecurityWithheld, "a read of GitHub by repository and ref, with the error text that quotes them", "", ""},
	"github_read_claims":              {RowSecurityWithheld, "a claim of a read of GitHub, by repository", "", ""},
	"github_reader_proofs":            {RowSecurityWithheld, "a reader's proof for a repository", "", ""},
	"github_repository_generations":   {RowSecurityWithheld, "a repository and the generation of its reads", "", ""},
	"github_repository_visibility":    {RowSecurityWithheld, "a repository and whether GitHub holds it public or private", "", ""},
	"github_snippet_files":            {RowSecurityWithheld, "a repository, a path and the contents of that file", "", ""},
	"github_snippet_refs":             {RowSecurityWithheld, "a repository and the ref a snippet was read at", "", ""},
	"issue_facts_computed":            {RowSecurityWithheld, "per-project bookkeeping of the Legion facts consumer, so a row names a project key", "", ""},
	"issue_resolved_fill":             {RowSecurityWithheld, "the fill's cursor: the issue key it reached", "", ""},
	"issue_sessions_fill":             {RowSecurityWithheld, "the fill's cursor: the issue key it reached", "", ""},
	"key_fills":                       {RowSecurityWithheld, "a key fill's cursor: the keyset of the last row it keyed, an issue key or a session id among them (slice 2k)", "", ""},
	"meaning_vectors_fill":            {RowSecurityWithheld, "the fill's cursor: an item's kind and id", "", ""},
	"meaning_vectors_owner_repairs":   {RowSecurityWithheld, "the kind and owner id of the item whose meaning vectors a worker owes a repair of", "", ""},
	"priority_members_fill":           {RowSecurityWithheld, "the fill's cursor: the issue key it reached", "", ""},
	"reference_excerpt_backoff":       {RowSecurityWithheld, "the id of the document whose excerpt read is backed off", "", ""},
	"refs_decisions_forms_owed":       {RowSecurityWithheld, "the id of the item a worker owes a decision form of", "", ""},
	"refs_decisions_forms_seed_owed":  {RowSecurityWithheld, "the id of the item a worker owes a seeded decision form of", "", ""},
	"refs_forms_owed":                 {RowSecurityWithheld, "the id of the comment, ask, message or document a worker owes a reference form of, and its last actor", "", ""},
	"refs_grammar_owed":               {RowSecurityWithheld, "the id of the item a worker owes a grammar read of", "", ""},
	"refs_result_forms_owed":          {RowSecurityWithheld, "the id of the item a worker owes a result form of", "", ""},
	"refs_store_forms_owed":           {RowSecurityWithheld, "the id of the item a worker owes a store form of", "", ""},
	"request_key_steps":               {RowSecurityWithheld, "the write steps of a request key, which name the rows that request wrote", "", ""},
	"request_keys":                    {RowSecurityWithheld, "a request's path, headers and answer bytes: any project's answer can be in one, so a row holds a project's text (#6138's accepted residual for the request role, plan departure 9, stays one)", "", ""},
	"search_items_bm25_fill":          {RowSecurityWithheld, "the fill's cursor: an item's kind and id", "", ""},
	"search_items_fill":               {RowSecurityWithheld, "the fill's cursor: an item's kind and id", "", ""},
	"search_items_queue":              {RowSecurityWithheld, "the (kind, item_id) pairs the search items worker owes, each naming one item of a project", "", ""},
	"session_titles_backfill":         {RowSecurityWithheld, "the fill's cursor: the session id it reached", "", ""},
	"text_tree_rebuild":               {RowSecurityWithheld, "the fill's cursor: the kind, owner and id of the text it reached", "", ""},
	"text_trees":                      {RowSecurityWithheld, "a text's tree by the sha256 of that text, so a row holds a project's text (#6138's accepted residual for the request role stays one: a row is found only by the sha256 of a text its reader has already read under row security)", "", ""},

	// X: no privilege for dispatch_app once slice 10's revokes land.
	"merge_bot_judgements":         {RowSecurityNoPrivilege, "system-only bot bookkeeping: the latest accepted evaluation number per repository, locked and advanced by mergebotstore.RecordGroup and read by LatestJudgement", "", ""},
	"merge_bot_outcome_claims":     {RowSecurityNoPrivilege, "system-only bot bookkeeping: database-clock rate claims for outcome reads, written by mergebotstore.ClaimOutcomeStep; no request reader", "", ""},
	"merge_bot_staging_claims":     {RowSecurityNoPrivilege, "system-only bot bookkeeping: the staging claim per repository, written and read only on the system pool", "", ""},
	"merge_bot_tree_claims":        {RowSecurityNoPrivilege, "system-only bot bookkeeping: the tree-check claim per repository, written and read only on the system pool", "", ""},
	"merge_group_cancel_calls":     {RowSecurityNoPrivilege, "the cancellation worker's durable GitHub force-cancel attempts, read and written only on the system pool", "", ""},
	"merge_group_cancel_events":    {RowSecurityNoPrivilege, "the cancellation intake and worker's durable repository and merge-group event records, read and written only on the system pool", "", ""},
	"merge_window_passes":          {RowSecurityNoPrivilege, "holds the merge window evaluator's pass over each repository of every project (repo, the fingerprints of the inputs it completed and has pending, its retry), read and written only on the system pool by the evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it once slice 10's revokes land, so no request can read a private project's repository through it", "", ""},
	"merge_window_post_attempts":   {RowSecurityNoPrivilege, "holds the merge window evaluator's tries to post a check run, by installation, with the repository and head of every project's pull request each posted to, read and written only on the system pool by the evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it or on its identity sequence once slice 10's revokes land, so no request can read a private project's repository or head through it", "", ""},
	"merge_window_verdicts":        {RowSecurityNoPrivilege, "holds the merge-window check run Dispatch last posted to each head of every project's repositories (repo, head_sha, its conclusion and title), read and written only on the system pool by the merge window's evaluator (mergewindow.Run) and read by no request; dispatch_app holds no privilege on it once slice 10's revokes land, so no request can read a private project's repository or verdict through it", "", ""},
	"priority_members_fields_fill": {RowSecurityNoPrivilege, "the progress of the stored-fields boot fill, read and written only on the system pool by CursorFill and api's priorityMembersFieldsFilled; dispatch_app holds no privilege on it once slice 10's revokes land", "", ""},
	"priority_members_order_fill":  {RowSecurityNoPrivilege, "the progress of the stored-order boot fill, read and written only on the system pool by CursorFill and api's priorityMembersOrderFilled; dispatch_app holds no privilege on it once slice 10's revokes land", "", ""},
	"pull_request_closes":          {RowSecurityNoPrivilege, "holds the stale pull request close pass's attempts on the pull requests of every project's issues (repo, number, issue_key), read and written only on the system pool by the closer (prclose); dispatch_app holds no privilege on it once slice 10's revokes land, so no request can read a private project's issue or repository through it", "", ""},
	"search_coverage_counts":       {RowSecurityNoPrivilege, reasonMainCoverage, "", ""},
	"search_coverage_deltas":       {RowSecurityNoPrivilege, reasonMainCoverage, "", ""},
	"search_coverage_filled":       {RowSecurityNoPrivilege, reasonMainCoverage, "", ""},
	"search_items":                 {RowSecurityNoPrivilege, "holds searchable text of every project, written on the system pool by the search items worker, synchronous drain and fill; request searches use reviewed owner-run BM25 candidate/count/keyed functions that apply existing item rules before limits and expose only keys, list/rank and the cached written_at needed for document metadata, never text or name; dispatch_app holds no table privilege once slice 10's revokes land", "", ""},
	"search_items_bm25_counts":     {RowSecurityNoPrivilege, "the word vectors and lengths of every project's searchable text, written beside search_items on the system pool and read by the bm25 candidate functions as the owner; dispatch_app holds no table privilege once slice 10's revokes land", "", ""},
	"word_records_cursor":          {RowSecurityNoPrivilege, "the reserved deployment-wide event-classification cursor, no request reader or writer; only owner work may advance it", "", ""},
	"writing_check_events":         {RowSecurityNoPrivilege, "owner-run writing and rewrite audit rows containing actor, session, reader and project details; InsertWritingCheckEvent writes them outside the request transaction", "", ""},

	// N: no policy, row security off.
	"access_events_scrubbed":                   {RowSecurityNone, reasonMachinery, "", ""},
	"access_group_members":                     {RowSecurityNone, reasonMachinery, "", ""},
	"access_groups":                            {RowSecurityNone, reasonMachinery, "", ""},
	"agent_read_tokens":                        {RowSecurityNone, reasonMachinery, "", ""},
	"applied_deliveries":                       {RowSecurityNone, "machinery: a GitHub delivery's id and the name of an effect it applied (delivery's appliedOnce), no content of a project", "", ""},
	"block_index_event_cursors":                {RowSecurityNone, reasonMachinery, "", ""},
	"broker_revocations":                       {RowSecurityNone, reasonMachinery, "", ""},
	"browser_principals":                       {RowSecurityNone, reasonMachinery, "", ""},
	"dashboard_assets":                         {RowSecurityNone, reasonMachinery, "", ""},
	"dashboard_build_assets":                   {RowSecurityNone, reasonMachinery, "", ""},
	"dashboard_builds":                         {RowSecurityNone, reasonMachinery, "", ""},
	"duty_holds":                               {RowSecurityNone, reasonMachinery, "", ""},
	"duty_passes":                              {RowSecurityNone, reasonMachinery, "", ""},
	"embedder_active":                          {RowSecurityNone, reasonMachinery, "", ""},
	"embeddings_rate_limit":                    {RowSecurityNone, reasonMachinery, "", ""},
	"event_horizon":                            {RowSecurityNone, reasonMachinery, "", ""},
	"github_connections":                       {RowSecurityNone, reasonMachinery, "", ""},
	"github_pending_links":                     {RowSecurityNone, reasonMachinery, "", ""},
	"github_rate_limits":                       {RowSecurityNone, reasonMachinery, "", ""},
	"graph_backfill_horizon":                   {RowSecurityNone, reasonMachinery, "", ""},
	"issue_facts_cursor":                       {RowSecurityNone, "machinery: the Legion facts consumer's feed cursors (events, legion_observations, delivery_changes) with no project column; CursorAge reads min(updated_at) under the request role", "", ""},
	"machine_login_revocations":                {RowSecurityNone, reasonMachinery, "", ""},
	"outbox_kept_expiry_cursor":                {RowSecurityNone, reasonMachinery, "", ""},
	"owner_lock_legacy_mark":                   {RowSecurityNone, reasonMachinery, "", ""},
	"parent_status_fix":                        {RowSecurityNone, reasonMachinery, "", ""},
	"people":                                   {RowSecurityNone, reasonMachinery, "", ""},
	"schema_migrations":                        {RowSecurityNone, reasonMachinery, "", ""},
	"search_text_versions_fill":                {RowSecurityNone, reasonMachinery, "", ""},
	"server_build_announcements":               {RowSecurityNone, reasonMachinery, "", ""},
	"server_process_excerpts_owed_by_document": {RowSecurityNone, "machinery: each server process's excerpt-reader registration, no content of a project; processes.Live reads it on its caller's store, and docs.fleetOwesExcerptsByRow reads it in a document version's request transaction", "", ""},
	"server_process_keyword_spec_vectors":      {RowSecurityNone, "machinery: each server process's keyword-reader version, no content of a project; processes.Live reads it on its caller's store, including request transactions for file writes and request-pool dashboard build reads", "", ""},
	"server_process_mergeable_barriers":        {RowSecurityNone, "machinery: a print-enabled process's exact mergeability cutoff, registered and pruned beside its server_processes row, as the sibling process-feature registrations", "", ""},
	"server_processes":                         {RowSecurityNone, reasonMachinery, "", ""},
	"session_projects_filled":                  {RowSecurityNone, reasonMachinery, "", ""},
	"suggestion_outcome_cursor":                {RowSecurityNone, reasonMachinery, "", ""},
	"text_tree_builds":                         {RowSecurityNone, reasonMachinery, "", ""},
	"user_sessions":                            {RowSecurityNone, reasonMachinery, "", ""},
}
