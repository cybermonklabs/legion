package storetest

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// IndexFault is one reason why a request's statement does not pass the index check. It holds no bound value.
//
// Where Refused is not nil, nothing was proved: Postgres has no plan for the statement or the check cannot read which
// functions it calls (Table and Function are empty), Table holds too few rows in the check's database, or the check
// could not tell how Function, which runs as its owner, reads Table. Where Closed is true, the statement reads or writes
// Table, whose policy for store.RequestRole is false: Postgres gives it no row and no error. Where Check is true, nothing
// was lost for certain: the request's plan looks into Table fewer times than the owner's, and each of its lookups keeps
// the columns of one of the owner's, so a person has to read both plans. Otherwise a search was lost: only the request
// reads Table whole, or it searches Table without the columns of the owner's Index Cond in Without, and by those in Kept.
type IndexFault struct {
	Table      string
	Without    []string
	Kept       []string
	Whole      bool
	Check      bool
	Closed     bool
	Function   string
	Refused    error
	Bitmaps    []string
	Place, SQL string
	Statements int
}

func (f IndexFault) String() string {
	var what string
	switch {
	case f.Refused != nil && f.Function != "":
		what = fmt.Sprintf("not proved: how %s, which runs as its owner, reads %s: %v", f.Function, cmp.Or(f.Table, "its tables"), f.Refused)
	case f.Refused != nil && f.Table != "":
		what = fmt.Sprintf("not proved: a plan reads %s: %v", f.Table, f.Refused)
	case f.Refused != nil:
		what = fmt.Sprintf("not judged: %v", f.Refused)
	case f.Closed:
		what = fmt.Sprintf("CLOSED: %s is a table of the server: its policy for %s is false, so the statement gets no row and no error", f.Table, store.RequestRole)
	case f.Function != "":
		what = fmt.Sprintf("lost index: %s, which runs as its owner, reads %s whole", f.Function, f.Table)
	case f.Check:
		what = fmt.Sprintf("CHECK: the request's plan looks into %s fewer times than the owner's, and each of its lookups is sound, with bitmap scans %s", f.Table, strings.Join(f.Bitmaps, " and "))
	case f.Whole:
		what = fmt.Sprintf("lost index: %s is read whole, with bitmap scans %s", f.Table, strings.Join(f.Bitmaps, " and "))
	default:
		what = fmt.Sprintf("lost index: %s is searched without %s, with bitmap scans %s", f.Table, strings.Join(f.Without, ", "), strings.Join(f.Bitmaps, " and "))
	}
	return fmt.Sprintf("%s | %d statements, the first at %s | %s", what, f.Statements, f.Place, excerpt(f.SQL))
}

const excerptShown = 240

func excerpt(sql string) string {
	text := []rune(strings.Join(strings.Fields(sql), " "))
	if len(text) <= excerptShown {
		return string(text)
	}
	return string(text[:excerptShown]) + "…"
}

// LostIndexes plans each statement as the tables' owner and as store.RequestRole, with bitmap scans off and on, on a
// new migrated database whose protected tables look large to the planner, and answers each fault (IndexFault). A
// statement that calls a function of schema public that runs as its owner is also executed there as store.RequestRole
// with the arguments it was first sent with, and the transaction's scan counters show how the function reads. All of
// it is rolled back.
//
// It first stores what rows, SQL run as the tables' owner, gives, and then its own rows, until each protected table
// holds at least 100. A table that its primary key and a check hold to one row gets that row, and no read of it is a
// loss. A test of a function that runs as its owner gives rows that the arguments find. One project is private there:
// while none is, each function that asks for the viewer's projects reads every project. Before it judges,
// the check proves its controls on the same database, and fails t where one gives another answer. Only an empty answer
// means no fault. LostIndexes logs each statement that Postgres has no plan for and each control that is not applicable,
// and fails t where there is no other statement to judge. Where TEST_INDEX_EVIDENCE_DIR names a directory, it writes what
// it judged there, arguments included, for the user of the process alone to read, and fails t where it cannot.
func (s *RequestStatements) LostIndexes(t testing.TB, rows ...string) []IndexFault {
	t.Helper()
	return s.judge(t, rows).faults
}

func (s *RequestStatements) judge(t testing.TB, rows []string) indexReport {
	t.Helper()
	statements := s.all()
	if len(statements) == 0 {
		t.Fatalf("storetest: no statement was sent as %s under this context, so there is none to judge", store.RequestRole)
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	report, err := judgeRequestStatements(testwait.Context(t), statements, rows, end, bounded, nil)
	if unwritten := keepEvidence(t.Name(), report, err); unwritten != nil {
		t.Errorf("storetest: %v", unwritten)
	}
	if err != nil {
		t.Fatalf("storetest: judge the request statements: %v", err)
	}
	for _, control := range report.notApplicable {
		t.Logf("storetest: %s", control)
	}
	for _, line := range report.oneRow.lines() {
		t.Logf("storetest: %s", line)
	}
	for _, skipped := range report.skipped {
		t.Logf("storetest: %s", skipped)
	}
	if report.skips() == len(statements) {
		t.Fatalf("storetest: Postgres has a plan for none of the %d statements sent as %s under this context, so there is none to judge", len(statements), store.RequestRole)
	}
	return report
}

// firstJudgedServer is PostgreSQL 18.7, the first that drops an index condition which applies a leaky function to a value
// of an outer query under a policy (CVE-2026-116327). An older server keeps the condition and so hides the loss.
const firstJudgedServer = 180007

type indexReport struct {
	server        string
	tooOld        bool
	faults        []IndexFault
	deferred      []deferredFunction
	unseen        []string
	skipped       []skippedStatements
	notApplicable []string
	oneRow        oneRowReads
	evidence      *indexEvidence
}

type oneRowRead struct {
	schema string
	sent   map[string]bool
}

type oneRowReads map[string]oneRowRead

func (r oneRowReads) add(table string, rows tableRows, statement requestStatement) {
	if _, held := r[table]; !held {
		r[table] = oneRowRead{schema: rows.oneRow, sent: map[string]bool{}}
	}
	r[table].sent[statement.sql] = true
}

func (r oneRowReads) lines() []string {
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(r)) {
		lines = append(lines, fmt.Sprintf("%s holds one row by its schema, %s: %d statements read it, and no read of it is a loss", table, r[table].schema, len(r[table].sent)))
	}
	return lines
}

type skippedStatements struct {
	reason     string
	first      requestStatement
	statements int
}

func (s skippedStatements) String() string {
	return fmt.Sprintf("SKIPPED: %s | %d statements, the first at %s | %s", s.reason, s.statements, s.first.place, excerpt(s.first.sql))
}

func (r *indexReport) skip(statement requestStatement, reason string) {
	for index := range r.skipped {
		if r.skipped[index].reason == reason {
			r.skipped[index].statements++
			return
		}
	}
	r.skipped = append(r.skipped, skippedStatements{reason: reason, first: statement, statements: 1})
}

func (r indexReport) skips() int {
	skips := 0
	for _, skipped := range r.skipped {
		skips += skipped.statements
	}
	return skips
}

// indexException excuses one read. One with a sender excuses a search of that Go function that lacks only the columns lost,
// and only while it still searches by the column kept, or reads the rows of a partial index where kept is partialIndexRows.
type indexException struct{ table, function, sender, lost, kept, reason, sizeBound string }

const partialIndexRows = "the rows of a partial index"

var indexExceptions = append(slices.Concat(repositoryListReads(), givenUpRepairReads(), eventKeyExceptions()), []indexException{
	{table: "projects", function: "dispatch_viewer_sees_every_project", reason: "deciding whether a reader sees every project reads every project", sizeBound: "one row per project, created by a person"},
	{table: "project_privacy_preparations", function: "request_pull_request_item_claim_marks", reason: "asks dispatch_privacy_active whether something is private", sizeBound: "one row per change of a project to private, asked by a person"},
	{table: "people", function: "request_pull_request_item_claim_marks", reason: "while nothing is private, a restricted member decides whether the marks matter", sizeBound: "one row per person who signed in"},
	{table: "projects", function: "dispatch_search_sees_every_project", reason: "deciding whether a reader sees every project reads every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_projects_cover_all", reason: "deciding whether a list of projects covers every project reads every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_viewer_projects", reason: "while nothing is private, the projects of an open viewer are every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_agent_standings", reason: "finds the projects hidden from the reader among every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_hidden_projects", reason: "asks dispatch_viewer_projects, which reads every project for an open viewer while nothing is private", sizeBound: "one row per project, created by a person"},
	{table: "project_privacy_preparations", function: "dispatch_privacy_active", reason: "the newest preparation of each project decides whether something is private", sizeBound: "one row per change of a project to private, asked by a person"},
	{table: "project_privacy_preparations", function: "dispatch_role_for_build", reason: "the newest preparation of each project decides whether something is private", sizeBound: "one row per change of a project to private, asked by a person"},
	{table: "row_security_switch", function: "dispatch_role_for_build", reason: "counts the rows of the switch, since only exactly one says that it is off", sizeBound: "one row"},
	{table: "project_privacy_preparations", function: "dispatch_viewer_projects", reason: "asks dispatch_privacy_active whether something is private", sizeBound: "one row per change of a project to private, asked by a person"},
	{table: "project_privacy_preparations", function: "dispatch_search_coverage", reason: "asks dispatch_privacy_active whether something is private", sizeBound: "one row per change of a project to private, asked by a person"},
	{table: "project_privacy_preparations", function: "dispatch_every_search_item_readable", reason: "asks dispatch_privacy_active whether something is private", sizeBound: "one row per change of a project to private, asked by a person"},
	{table: "projects", function: "dispatch_search_items", reason: "asks dispatch_search_sees_every_project whether the reader sees every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_search_builtin_candidates", reason: "asks dispatch_search_sees_every_project whether the reader sees every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_search_items_terms", reason: "asks dispatch_viewer_projects, which reads every project for an open viewer while nothing is private", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_comment_search_keys", reason: "asks dispatch_search_sees_every_project whether the reader sees every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_search_term_counts", reason: "asks dispatch_search_sees_every_project whether the reader sees every project", sizeBound: "one row per project, created by a person"},
	{table: "search_term_queue", function: "dispatch_search_term_counts",
		reason:    "finds the queued writes of the hidden status comments, for which no index serves, and only while a project is private or a member is limited",
		sizeBound: "the writes since the last refresh, which runs every ten minutes; in a pod 20,000 rows took 6 ms, and the related check has 5 s"},
	{table: "projects", function: "dispatch_search_condition_words", reason: "asks dispatch_search_sees_every_project whether the reader sees every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "dispatch_search_coverage", reason: "asks dispatch_search_sees_every_project whether the reader sees every project", sizeBound: "one row per project, created by a person"},
	{table: "projects", function: "session_content_visible", reason: "a server of an earlier build asks it whether a session's person sees a project that the reader does not, among every project", sizeBound: "one row per project, created by a person"},
	{table: "search_coverage_counts", function: "dispatch_search_coverage", reason: "sums every stored coverage count, as main does", sizeBound: "one row per kind, model and state"},
	{table: "search_coverage_deltas", function: "dispatch_search_coverage", reason: "sums stored coverage deltas under its statement limit, as main does", sizeBound: "limit 100001 in the statement"},
	{
		table: "backlink_pending", function: "dispatch_kept_ask_counts_v1",
		reason:    "it reads the whole list of pending changes on purpose, to see whether one of them reaches the ask",
		sizeBound: "limit 1001 in the function",
	},
	{
		table: "projects", function: "dispatch_kept_ask_counts_v1",
		reason:    "it asks whether the reader sees every project, so it compares each one",
		sizeBound: "one row for each project",
	},
	{
		table: "ci_check_runs", sender: "internal/dispatch/cievents.readRecordsIn", lost: "repo", kept: "head_sha",
		reason:    "a commit is a commit of few repositories, and the policy keeps lower(repo) out of the search",
		sizeBound: "one search for each repository; 300,000 runs of 26 repositories took 112 buffers",
	},
	{
		table: "ci_check_suites", sender: "internal/dispatch/cievents.readSuites", lost: "repo", kept: "head_sha",
		reason:    "a commit is a commit of few repositories, and the policy keeps lower(repo) out of the search",
		sizeBound: "one search for each repository, of fewer rows than ci_check_runs",
	},
	{
		table: "ci_commit_statuses", sender: "internal/dispatch/cievents.readStatuses", lost: "repo", kept: "head_sha",
		reason:    "a commit is a commit of few repositories, and the policy keeps lower(repo) out of the search",
		sizeBound: "one search for each repository, of fewer rows than ci_check_runs",
	},
	{
		table: "ci_workflow_runs", sender: "internal/dispatch/cievents.collect[...]", lost: "repo", kept: "head_sha",
		reason:    "a commit is a commit of few repositories, and the policy keeps lower(repo) out of the search",
		sizeBound: "one search for each repository, of fewer rows than ci_check_runs",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/delivery.pullRequestReadVia", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository; 47,764 heads took 8 buffers",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/delivery.(*Attributor).HeadsAttributedTo", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository; 47,764 heads of 26 repositories took 392 buffers",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/delivery.readMerged", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository; 85 answered heads among 48,701 of 5 repositories took 342 buffers, 340 as the owner",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/delivery.readMerged", lost: "repo", kept: "head_ref",
		reason:    "few repositories have a branch of one name, and the policy keeps lower(repo) out of the search",
		sizeBound: "one search for each repository with a merged pull request; 48,701 heads of 5 repositories took 35 buffers",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/delivery.HeadStoredAt", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/api.(*server).goingItemBodies", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/api.goingItemTextProtected", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/api.(*server).visiblePullRequests", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/api.checkStateSubjects", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "pull_request_heads", sender: "internal/dispatch/delivery/githubfacts.snapshot.pullRequest", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "pull_request_former_heads", sender: "internal/dispatch/api.checkStateSubjects", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "the earlier heads of one pull request for each repository; 95,528 former heads took 114 buffers",
	},
	{
		table: "merge_bot_pull_request_claims", sender: "internal/dispatch/delivery.MergeBotClaimedHeads", lost: "repo", kept: "body_issue_key",
		reason:    "few pull requests name one issue, and the policy keeps lower(repo) out of the search",
		sizeBound: "the pull requests whose text names one issue",
	},
	{
		table: "pull_request_link_reads", sender: "internal/dispatch/delivery.MergeBotClaimedHeads", lost: "repo", kept: "number",
		reason:    "a repository holds a number once, or once for each spelling of its name",
		sizeBound: "at most one row for each spelling of each repository",
	},
	{
		table: "issues", sender: "internal/dispatch/api.(*standingFacts).learnOpened", lost: "repo", kept: "project_key",
		reason:    "only a limited member asks, about the projects that he sees, and the policy keeps lower(repo) out of the search",
		sizeBound: "the issues of those projects that name a repository; with 30,215 issues in one project it took 830 buffers and 9 ms",
	},
}...)

// givenUpRepairReads are the searches of the view ci_repair_needs for one commit. The view finds its rows by lower(repo) and
// the commit and holds no id of the repository, so a policy leaves it the commit alone.
func givenUpRepairReads() []indexException {
	const (
		sender = "internal/dispatch/cievents.readGaveUp"
		reason = "the view finds its rows by lower(repo) and the commit and holds no id, and the policy keeps lower(repo) out of the search"
		cost   = "; with 47,764 heads and 300,000 check runs of 26 repositories the statement took 101 ms for 85 commits as dispatch_open, 93 ms as the owner"
	)
	var reads []indexException
	for _, table := range []string{
		"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs", "pull_request_heads",
	} {
		reads = append(reads, indexException{
			table: table, sender: sender, lost: "repo", kept: "head_sha", reason: reason, sizeBound: "one search for each repository" + cost,
		})
	}
	return append(reads, indexException{
		table: "pull_request_heads", sender: sender, lost: "number, repo", kept: partialIndexRows,
		reason:    reason + "; the planner can then begin with the open pull requests",
		sizeBound: "the open pull requests, which pull_request_heads_open_stale holds" + cost,
	})
}

// repositoryListReads are the whole reads of the two repository lists and of the admissions, which ask by the same links,
// each of a table or of a partial index with few rows. A statement asks once, only while a project is private.
func repositoryListReads() []indexException {
	var reads []indexException
	for table, bound := range map[string]string{
		"architecture_sources":       "one row per source of a project, added by a person",
		"merge_bot_staging_left":     "the departures that nobody was told of, which merge_bot_staging_left_untold holds",
		"merge_bot_stagings":         "the batches with a member that nobody was told of, which merge_bot_stagings_untold_members holds",
		"merge_window_stack_lending": "one row per stack that lends its rank at present",
		"projects":                   "one row per project, created by a person",
		"pull_request_closes":        "the closes that have not ended, which pull_request_closes_unfinished holds",
		"spec_sources":               "one row per source of a project, added by a person",
	} {
		for _, function := range []string{
			"dispatch_viewer_closed_repositories", "dispatch_viewer_hidden_named_repositories", "pull_request_item_admission", "pull_request_items_admission",
		} {
			reads = append(reads, indexException{table: table, function: function, reason: "it compares each repository that a project names", sizeBound: bound})
		}
	}
	return reads
}

func eventKeyExceptions() []indexException {
	var exceptions []indexException
	for _, function := range store.EventKeyFunctionsForTest() {
		exceptions = append(exceptions, indexException{table: "projects", function: function,
			reason: "asks dispatch_projects_cover_all whether the reader sees every project", sizeBound: "one row per project, created by a person"})
	}
	return exceptions
}

func checkExceptions(exceptions []indexException) error {
	for _, exception := range exceptions {
		if exception.table == "" && exception.function == "" || exception.reason == "" || exception.sizeBound == "" {
			return fmt.Errorf("the exception of the table %q and the function %q must name one of them, its reason and the bound of the table's size",
				exception.table, exception.function)
		}
		if named := []string{exception.sender, exception.lost, exception.kept}; slices.Contains(named, "") && strings.Join(named, "") != "" {
			return fmt.Errorf("the exception of the table %q must name its sender %q, the column it lost %q and the column it keeps %q together",
				exception.table, exception.sender, exception.lost, exception.kept)
		}
	}
	return nil
}

func withoutExceptions(faults []IndexFault, exceptions []indexException) (kept []IndexFault, err error) {
	if err := checkExceptions(exceptions); err != nil {
		return nil, err
	}
	for _, fault := range faults {
		if !slices.ContainsFunc(exceptions, func(exception indexException) bool { return exception.admits(fault) }) {
			kept = append(kept, fault)
		}
	}
	return kept, nil
}

func (e indexException) admits(fault IndexFault) bool {
	if e.table != fault.Table || e.function != fault.Function || fault.Closed || fault.Function == "" && fault.Refused != nil {
		return false
	}
	if e.sender == "" {
		return true
	}
	kept := slices.Contains(fault.Kept, e.kept) || e.kept == partialIndexRows && !fault.Whole && len(fault.Kept) == 0
	return kept && strings.HasPrefix(fault.Place, e.sender+" (") && strings.Join(fault.Without, ", ") == e.lost
}

func checkRequestIndexes(bound time.Time, w io.Writer) bool {
	statements, testsOnly := processStatements.serverStatements()
	if len(statements) == 0 && testsOnly == 0 {
		return true
	}
	if len(statements) == 0 {
		fmt.Fprintf(w, "storetest: request index check: 0 statements sent as %s, %d sent by tests alone\n",
			store.RequestRole, testsOnly)
		if silent := silentRoutes(); len(silent) > 0 {
			fmt.Fprintf(w, "storetest: the request index check says nothing of the %d mounted routes that sent no statement as %s in this process: %s\n",
				len(silent), store.RequestRole, strings.Join(silent, ", "))
		}
		return true
	}
	began := time.Now()
	report, err := judgeProcessStatements(statements, bound)
	if err == nil && report.tooOld {
		fmt.Fprintf(w, "storetest: the request index check judges none of the %d statements sent as %s: PostgreSQL %s is older than 18.7 and keeps index searches that production loses\n",
			len(statements), store.RequestRole, report.server)
		return true
	}
	if report.evidence != nil {
		report.evidence.SentByTestsAlone = testsOnly
	}
	unwritten := keepEvidence(processEnd, report, err)
	if unwritten != nil {
		fmt.Fprintf(w, "storetest: FAIL: %v\n", unwritten)
	}
	var faults []IndexFault
	if err == nil {
		faults, err = withoutExceptions(report.faults, indexExceptions)
	}
	if err != nil {
		fmt.Fprintf(w, "storetest: FAIL: the request index check could not judge the %d statements sent as %s: %v\n", len(statements), store.RequestRole, err)
		return false
	}
	fmt.Fprintf(w, "storetest: request index check: %d statements sent as %s, %d of them skipped, %d faults and %d excepted, %d proved by the function catalogue, %d sent by tests alone, in %s on PostgreSQL %s\n",
		len(statements), store.RequestRole, report.skips(), len(faults), len(report.faults)-len(faults), len(report.deferred), testsOnly, time.Since(began).Round(time.Millisecond), report.server)
	for _, control := range report.notApplicable {
		fmt.Fprintf(w, "storetest: %s\n", control)
	}
	for _, line := range report.oneRow.lines() {
		fmt.Fprintf(w, "storetest: %s\n", line)
	}
	for _, skipped := range report.skipped {
		fmt.Fprintf(w, "storetest: %s\n", skipped)
	}
	for _, fault := range faults {
		fmt.Fprintf(w, "storetest: FAIL: %s\n", fault)
	}
	fmt.Fprintf(w, "storetest: the request index check does not see what runs inside a trigger, inside a function that only a policy or a view calls, in a server process that a test started, or inside these functions, which run with their caller's rights: %s\n",
		namesOrNone(report.unseen))
	if silent := silentRoutes(); len(silent) > 0 {
		fmt.Fprintf(w, "storetest: the request index check says nothing of the %d mounted routes that sent no statement as %s in this process: %s\n",
			len(silent), store.RequestRole, strings.Join(silent, ", "))
	}
	return len(faults) == 0 && unwritten == nil
}

func judgeProcessStatements(statements []requestStatement, bound time.Time) (indexReport, error) {
	raw, _, err := serverFromEnv()
	if err != nil {
		return indexReport{}, err
	}
	shared.once.Do(func() { shared.err = openAdmin(raw, bound, true) })
	if shared.err != nil {
		return indexReport{}, fmt.Errorf("open the admin pool: %w", shared.err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), bound)
	defer cancel()
	var report indexReport
	if err := shared.admin.QueryRow(ctx, `select current_setting('server_version'), current_setting('server_version_num')::int < $1`,
		firstJudgedServer).Scan(&report.server, &report.tooOld); err != nil {
		return indexReport{}, fmt.Errorf("read the server's version: %w", err)
	}
	if report.tooOld {
		return report, nil
	}
	return judgeRequestStatements(ctx, statements, nil, bound, true, ownerFunctionProofs)
}

func judgeRequestStatements(ctx context.Context, statements []requestStatement, rows []string, end time.Time, bounded bool, proofs map[string]OwnerFunctionProof) (indexReport, error) {
	template, err := makeOpen(end, bounded)
	if err != nil {
		return indexReport{}, fmt.Errorf("prepare Open's template: %w", err)
	}
	name, err := runDatabaseName(testDatabasePrefix)
	if err != nil {
		return indexReport{}, err
	}
	again := func() (string, error) { return resolveOpenTiming(end, bounded, false) }
	if _, err := createFrom(template, again, func(from string) error {
		return adminExecUntil(end, bounded, cloneStatement(name, from))
	}); err != nil {
		return indexReport{}, fmt.Errorf("clone Open's template: %w", err)
	}
	defer dropDatabase(name)
	if err := productionSettings(end, bounded, name, "the request index check's database"); err != nil {
		return indexReport{}, err
	}
	connect, err := testdb.WithConnectEnd(databaseURL(shared.server, name), end, bounded)
	if err != nil {
		return indexReport{}, err
	}
	config, err := store.ConnConfig(connect)
	if err != nil {
		return indexReport{}, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return indexReport{}, fmt.Errorf("connect to the request index check's database: %w", err)
	}
	defer closeWithin(conn)
	return checkStatementsWithProofs(ctx, conn, statements, rows, proofs)
}

func checkStatements(ctx context.Context, conn *pgx.Conn, statements []requestStatement, rows []string) (indexReport, error) {
	return checkStatementsWithProofs(ctx, conn, statements, rows, nil)
}

func checkStatementsWithProofs(ctx context.Context, conn *pgx.Conn, statements []requestStatement, rows []string, proofs map[string]OwnerFunctionProof) (indexReport, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return indexReport{}, fmt.Errorf("begin the check's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	catalog, err := prepareTables(ctx, tx, rows)
	if err != nil {
		return indexReport{}, err
	}
	proved, notApplicable, err := proveControls(ctx, tx, catalog)
	if err != nil {
		return indexReport{}, err
	}
	report, err := judgeStatements(ctx, tx, statements, catalog, true, proofs)
	report.server, report.notApplicable = conn.PgConn().ParameterStatus("server_version"), notApplicable
	if err == nil && report.evidence != nil {
		err = report.evidence.describe(ctx, tx, catalog, proved, notApplicable)
	}
	return report, err
}

func closedRefusal(owner, request statementSearches, catalog checkCatalog) bool {
	if owner.refused != nil || request.refused == nil || !store.ReadSQLState(request.refused).Is(pgerrcode.InsufficientPrivilege) {
		return false
	}
	for table := range owner.tables {
		if slices.Contains(catalog.closedRevoked, table) {
			return true
		}
	}
	return false
}

func judgeStatements(ctx context.Context, tx pgx.Tx, statements []requestStatement, catalog checkCatalog, execute bool, proofs map[string]OwnerFunctionProof) (indexReport, error) {
	if _, err := tx.Exec(ctx, "set local role none"); err != nil {
		return indexReport{}, fmt.Errorf("become the tables' owner: %w", err)
	}
	owner, err := searchesOf(ctx, tx, statements, catalog.partial)
	if err != nil {
		return indexReport{}, fmt.Errorf("plan the statements as the owner: %w", err)
	}
	if _, err := tx.Exec(ctx, "set local role "+store.RequestRole); err != nil {
		return indexReport{}, fmt.Errorf("become %s: %w", store.RequestRole, err)
	}
	if err := store.SetViewer(ctx, tx, store.Viewer{Open: true, Sees: catalog.projects}); err != nil {
		return indexReport{}, fmt.Errorf("give the plans a viewer: %w", err)
	}
	request, err := searchesOf(ctx, tx, statements, catalog.partial)
	if err != nil {
		return indexReport{}, fmt.Errorf("plan the statements as %s: %w", store.RequestRole, err)
	}

	report := indexReport{oneRow: oneRowReads{}}
	found := faultList{}
	deferred := deferredList{}
	called := make([][]string, len(statements))
	reads := make([]map[string]tableReads, len(statements))
	for index, statement := range statements {
		if owner[index].skipped != "" {
			report.skip(statement, owner[index].skipped)
			continue
		}
		functions, unread := catalog.calledIn(statement.sql)
		if unread != nil {
			found.add(statement, IndexFault{Refused: unread})
		}
		for _, function := range functions {
			if body := catalog.bodies[function]; body.OwnerRun {
				called[index] = append(called[index], function)
			} else {
				report.unseen = append(report.unseen, body.Name)
			}
		}
		if closedRefusal(owner[index], request[index], catalog) {
			for table := range owner[index].tables {
				if slices.Contains(catalog.closed, table) {
					found.add(statement, IndexFault{Table: table, Closed: true})
				}
			}
			continue
		}
		if refused := planRefusal(owner[index].refused, request[index].refused); refused != nil {
			found.add(statement, IndexFault{Refused: refused})
			continue
		}
		comparePlans(statement, owner[index], request[index], catalog, found, report.oneRow)
		if execute {
			if reads[index], err = judgeCalls(ctx, tx, statement, called[index], request[index], catalog, found, report.oneRow, proofs, deferred); err != nil {
				return indexReport{}, err
			}
		}
	}
	slices.Sort(report.unseen)
	report.unseen = slices.Compact(report.unseen)
	report.faults = found.sorted()
	report.deferred = deferred.sorted()
	if execute && evidenceDirectory() != "" {
		report.evidence = evidenceOf(statements, owner, request, called, reads, catalog, found, deferred)
	}
	return report, nil
}

func planRefusal(owner, request error) error {
	if owner != nil {
		return fmt.Errorf("Postgres has no plan for it as the owner: %w", owner)
	}
	if request != nil {
		return fmt.Errorf("Postgres has no plan for it as %s: %w", store.RequestRole, request)
	}
	return nil
}

func comparePlans(statement requestStatement, owner, request statementSearches, catalog checkCatalog, found faultList, oneRow oneRowReads) {
	for table := range owner.tables {
		if slices.Contains(catalog.closed, table) {
			found.add(statement, IndexFault{Table: table, Closed: true})
		}
	}
	for mode, bitmaps := range bitmapScans {
		tables := map[string][]indexSearch{}
		maps.Copy(tables, owner.byTable[mode])
		maps.Copy(tables, request.byTable[mode])
		for table := range tables {
			rows, known := catalog.protected[table]
			if !known || slices.Contains(catalog.closed, table) {
				continue
			}
			if rows.refused != nil {
				found.add(statement, IndexFault{Table: table, Refused: rows.refused})
				continue
			}
			if rows.oneRow != "" {
				oneRow.add(table, rows, statement)
				continue
			}
			wanted, searches := owner.byTable[mode][table], request.byTable[mode][table]
			whole, lost := lostSearches(wanted, searches)
			if whole {
				found.add(statement, IndexFault{Table: table, Whole: true, Bitmaps: []string{bitmaps}})
			}
			for _, search := range lost {
				found.add(statement, IndexFault{Table: table, Without: search.without, Kept: search.kept, Bitmaps: []string{bitmaps}})
			}
			if !whole && len(lost) == 0 && len(searches) < len(wanted) {
				found.add(statement, IndexFault{Table: table, Check: true, Bitmaps: []string{bitmaps}})
			}
		}
	}
}

type heldFault struct {
	IndexFault
	sent map[string]bool
}

type faultList map[string]*heldFault

func (l faultList) add(statement requestStatement, fault IndexFault) {
	about := statement.sql
	switch {
	case fault.Refused != nil && (fault.Table != "" || fault.Function != ""):
		about = fault.Refused.Error()
	case fault.Refused != nil:
		about += "\x00" + fault.Refused.Error()
	}
	key := strings.Join([]string{fault.Table, fault.Function, strings.Join(fault.Without, ","), strings.Join(fault.Kept, ","),
		fmt.Sprint(fault.Whole, fault.Check, fault.Closed), about}, "\x00")
	held := l[key]
	if held == nil {
		fault.Place, fault.SQL = statement.place, statement.sql
		held = &heldFault{IndexFault: fault, sent: map[string]bool{}}
		l[key] = held
	}
	held.sent[statement.sql] = true
	for _, bitmaps := range fault.Bitmaps {
		if !slices.Contains(held.Bitmaps, bitmaps) {
			held.Bitmaps = append(held.Bitmaps, bitmaps)
		}
	}
}

func (l faultList) sorted() []IndexFault {
	var faults []IndexFault
	for _, key := range slices.Sorted(maps.Keys(l)) {
		fault := l[key].IndexFault
		fault.Statements = len(l[key].sent)
		faults = append(faults, fault)
	}
	return faults
}

type lostSearch struct{ without, kept []string }

func lostSearches(owner, request []indexSearch) (whole bool, lost []lostSearch) {
	servedBy := make([]int, len(request))
	for candidate := range servedBy {
		servedBy[candidate] = -1
	}
	var serve func(wanted int, tried []bool) bool
	serve = func(wanted int, tried []bool) bool {
		for candidate, search := range request {
			if tried[candidate] || len(missingFrom(search.columns, owner[wanted].columns)) > 0 {
				continue
			}
			tried[candidate] = true
			if servedBy[candidate] < 0 || serve(servedBy[candidate], tried) {
				servedBy[candidate] = wanted
				return true
			}
		}
		return false
	}
	var unserved, weaker [][]string
	withoutColumns := 0
	for wanted, search := range owner {
		if len(search.columns) == 0 {
			withoutColumns++
		} else if !serve(wanted, make([]bool, len(request))) {
			unserved = append(unserved, search.columns)
		}
	}
	for candidate, search := range request {
		switch {
		case servedBy[candidate] >= 0:
		case len(search.columns) == 0 && withoutColumns > 0:
			withoutColumns--
		default:
			weaker = append(weaker, search.columns)
		}
	}
	for len(unserved) > 0 && len(weaker) > 0 {
		wanted, by, nearest := 0, 0, missingFrom(weaker[0], unserved[0])
		for i := range unserved {
			for j := range weaker {
				if missing := missingFrom(weaker[j], unserved[i]); len(missing) < len(nearest) {
					wanted, by, nearest = i, j, missing
				}
			}
		}
		lost = append(lost, lostSearch{without: nearest, kept: weaker[by]})
		unserved = slices.Delete(unserved, wanted, wanted+1)
		weaker = slices.Delete(weaker, by, by+1)
	}
	return wholeReads(request) > wholeReads(owner), lost
}

func wholeReads(searches []indexSearch) int {
	whole := 0
	for _, search := range searches {
		if search.whole {
			whole++
		}
	}
	return whole
}

func missingFrom(searched, wanted []string) []string {
	return slices.DeleteFunc(slices.Clone(wanted), func(column string) bool { return slices.Contains(searched, column) })
}
