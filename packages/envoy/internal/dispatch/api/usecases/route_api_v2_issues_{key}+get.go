package usecases

import (
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:      routing.SightPath,
		OwnerRules: []ownerrule.Rule{store.OwnerCountsIssueRuns, store.OwnerJudgesChecks},
		Read:       core.AnswersAtACut(core.ReadNoHistoryNoted("With include=checks or include=check_heads: "+checkkit.IssueResultsWriteNote), apiissues.IssueReadAtACutText),
		Judge:      &routing.JudgeAdmission{Queries: []url.Values{{}, {"exclude": {"artifacts"}}}},
		Description: "Read one issue: its own fields, and artifacts, its documents, files and images in " +
			"creation order as GET /api/v2/issues/{key}/artifacts lists them. exclude=artifacts leaves artifacts " +
			"out: the answer is then the issue's own fields and the members include= names, read with no " +
			"statement on the issue's documents unless include= names approval_gate, design_gates or milestones. It carries " + issuekit.IssuePriorityFields +
			". include= adds, each as a member of its " +
			"name: blocks, the keys of the issues whose blocked_by names it and that the caller can see, sorted, [] when none, and beside it " +
			"plan_needed_by, the stored qualified plan needs of other issues into it: each a task of another issue's " +
			"selected task-form plan that needs this issue or a task of it, as {issue, task, reference}, the waiting " +
			"issue, the waiting task's key and the need as that plan stores it, sorted by issue then task, [] when none; " +
			"plan_needs, the stored qualified plan needs of this issue's selected task-form plan into other issues, as " +
			"{issue, task, reference}, the issue needed, the waiting task's key and the need as stored, sorted by issue " +
			"then task, [] when none. blocked_by holds issue links alone: a plan need is in neither blocked_by nor " +
			"blocks. plan_needs and plan_needed_by leave out a need whose other issue the caller cannot see; " +
			"comment_count, how many comments GET /api/v2/issues/{key}/comments lists with no " +
			"artifact=, 0 when it holds none; progress, {tasks, children}: its spec's task-list items (`- [ ]` and " +
			"`- [x]`, nested lists included) and its direct children that the caller can see, each as {done, total} and null when it has none; " +
			"open_asks, its open asks, oldest first, each as GET " +
			"/api/v2/asks answers it; children, its direct children, each with a rollup of its subtree and with " +
			"plan_needs, the child's stored qualified plan needs as plan_needs names them, left out when it holds none " +
			"the caller can see; design_gates, the " +
			"document each design-gate step records and whether the deployment's gate holds the issue's tree on it, null " +
			"where the daemon said " +
			"nothing, in step order, without a step whose document the caller cannot see; reach, where its route reaches now and what state the session holding its " +
			"claim is in, read from the Envoy listener, each null where there is none; where the listener did not " +
			"answer, a route's route_status is unknown with route_status_reason unreachable or refilling, a session " +
			"holder's holder_state is unknown, and route_holder, last_seen and takeable_at are null; " +
			"a route reads no_holder where the caller may not see its holder or the project of its role, and where they may not see the session that " +
			"holds the claim, last_seen is null, holder_state is gone and takeable_at is now if the claim can be taken " +
			"now, and else holder_state is unknown; " +
			"referenced_by_count, how many references to it stand; pull_request, one pull request that Dispatch " +
			"attributes to it, as {repo, number, state, url}: the open one with the highest number, else the one that " +
			"merged last, else the closed one with the highest number, left out when it has none (GET " +
			"/api/v2/issues/{key}/pull-requests lists each of them); approval_gate, the approval of each document that " +
			"its design gate waits for, as {step, artifact_id, approval}: a line for each step its project gates, in the " +
			"project's order, or one line for its primary document, with no step, where the project gates none or the " +
			"issue is a child in its project, with artifact_id and approval null where that document does not exist, and " +
			"approval in the shape a row of artifacts carries; conversation_nodes, whether its conversation tree (GET " +
			"/api/v2/issues/{key}/tree?view=conversation) holds a requirement or a check in any state, except one that its own writer withdrew: " +
			"posts and asks do not count, and a node the caller cannot see is not counted; and legion, " +
			"its Legion state from what the Legion intake recorded of the daemon of its project, the body a " +
			"/ws/live legion_issue view of it carries. In legion, configured is whether that project names a Legion " +
			"daemon, state is null where the daemon does not record the issue, read is the newest read of the daemon, " +
			"{at, ok, error}, for a caller who does not see every project the newest one about projects they see, " +
			"or null where none was recorded, and runs_revision counts the tuples of its runs, 0 with no " +
			"run, and grows with each write of a run that stores something new; a write sent again leaves it. " +
			"In state, phase_since is when Dispatch stored the phase, and phase_start_seen is false where that phase is " +
			"the first that Dispatch stored for the issue; roles has one entry for each role with a claim, [] when none " +
			"has one; slot is the index of the slot the issue holds, or null; waiting_line is {place, length}, place " +
			"counted from 1 and length the number of issues in the daemon's waiting line, or null where that line does " +
			"not name the issue; blocked_by lists the issues that block it in the daemon's order, [] when none, and needs " +
			"is the same list: for a parent in awaiting_children they are the daemon's open child issues, not blocker " +
			"links; and waiting_on is what the issue waits on from a person, {kind, ask, artifact_id, gate_version, " +
			"since, answered_at, answered_by}, each member but kind absent where the daemon wrote none. waiting_on is " +
			"null when there is no wait, and also when what the daemon stored does not decode or names no kind, which " +
			"Dispatch logs with the issue key. For a caller who does not see every project, blocked_by and needs " +
			"leave out each issue that they cannot see; place and length in waiting_line count only the issues that " +
			"they can see; waiting_on is null when the question or the document that it names is one that they " +
			"cannot see; and the error of a read that failed is one fixed sentence, which does not give the " +
			"daemon's error. A project that names no daemon is not refused: its issue answers " +
			"configured false, state null and read null, whatever rows an earlier daemon left, and its runs_revision. " +
			"The read gives " + apiissues.CheckInMemberText + " (check_in is also the member of the issue lists' include=check_in " +
			"and of the answer of a PATCH of check_in); and " + apiissues.CheckInRemindersText + ". " +
			"milestones gives the current milestones by order then id, [] when none. Each milestone keeps its ordered " +
			"task keys and lists the ones that have left the selected plan in missing_tasks. issues lists readable " +
			"member keys and issue_details gives their summaries. omitted_issues counts unreadable members. " +
			"waits_for gives milestone IDs, readable issue keys and readable ask IDs, with omitted_issues and " +
			"omitted_asks for unreadable waits. ask_details gives the current title, state, recipient and issue for " +
			"each readable ask wait. expected_at, expected_first_at, expected_set_at and expected_set_by give " +
			"the current delivery estimate, first estimate, recording time and writer. Dispatch reads these " +
			"members only when include= names them. checks gives the checks of its Verification document in the order of the " +
			"document, each as one short line: its words, when and branches it applies to, whether a pass stands and why, " +
			"deciding_results, the few results that its state comes from, and result_count. check_heads gives the same checks with " +
			"every member that GET /api/v2/issues/{key}/checks gives them but results: what each was compared with, pass_stands " +
			"with its subjects, and ci; and ci_results, the results that Dispatch reads from CI runs. Both are [] where the issue has no " +
			"Verification document. at=<commit>, " + commitid.Words + ", compares the checks with that one commit in place of the heads and " +
			"the merges of the issue's pull requests; any other value, and an at= with neither of the two, is 400 INVALID_QUERY. " +
			"404 ISSUE_NOT_FOUND for an issue " +
			"that does not exist. include=blocker_evidence adds the facts needed to check when a code dependency merged. " +
			"It includes the issue's creation time and each move out of done through the returned last_seq. " +
			"It lists generation starts in generation order, using the earlier of Dispatch's first observation " +
			"of that generation and its first step start. It lists every plan version, " +
			"started merge steps with pull requests, and current dependents with their link times. " +
			"A dependent whose selected task-form plan needs the issue, or a task of it, carries via plan_needs, its waiting " +
			"task's key in task, the need as stored in reference, and as linked_at when the newest version of that plan " +
			"was written. A dependent whose blocked_by names the issue carries no via. A dependent the caller cannot see " +
			"is left out, whichever way it waits. " +
			"It lists every attributed pull request in any state and each linked GitHub pull request, even without a cached head. " +
			"Each list is empty when it has no entries." +
			" A plan task's needs leaves out each need of an issue the caller cannot see, and is null if the plan did not " +
			"record its dependencies." +
			" For a Todo child in a listed Legion tree, include=legion also returns start_wait " +
			"alongside the issue's status. It names what keeps the child from starting, " +
			"even if the child or parent has no daemon record: daemon_not_configured, daemon_unreachable, dependency " +
			"(an issue that the caller can see holds it), capacity (in the daemon's waiting line), approval (the design gate is closed), held, or awaiting_daemon " +
			"(no start or wait reported yet). start_hold_reason gives the daemon's reason when it reported a hold and the caller can see the issue that the reason rests on." +
			apiissues.IssueTimelineText +
			" With exclude=artifacts and no include, the response has the issue fields from PATCH " +
			"/api/v2/issues/{key}, without artifacts or write advice. With exclude=artifacts and no includes, the " +
			"handler batches two statements in one round trip: the issue row and its external links. A cancelled issue " +
			"includes cancelled_close_seq from its latest close event. This read does not query documents, versions, asks, " +
			"comments or children. If Dispatch-Trees: 1 is set " +
			"and the components attachment has mode none, the response also has the stored reason tree in " +
			"components_reason_tree. The Legion daemon uses exclude=artifacts for its IssueRow read. This route rejects undeclared query keys with 400 QUERY_KEY_UNKNOWN " +
			"before any issue lookup. A server that predates exclude names that key in the refusal.",
		Handler:  (&Server{Server: s}).getIssueV2,
		Resource: "issues", Kind: routing.KindItem, Key: "{key}",
		Query:        apiissues.IssueReadV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: apiissues.IssueReadV2{}},
		AbsentFields: apiissues.IssueReadAbsentFields(),
		Refusals: documentkit.VersionAtTheCutRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.FormNotServedAtACutRefusal,
			apicode.Refusal{Condition: apicode.IssueChecksAtNotCommit, Code: apicode.InvalidQuery}),
	}
})
