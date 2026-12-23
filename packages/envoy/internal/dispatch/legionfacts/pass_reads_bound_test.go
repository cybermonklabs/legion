package legionfacts

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// baseObservationsStatement is metrics' readObservations statement at fa1a7917 of
// cybermonklabs/legion (legion/metrics/population.go), frozen verbatim: the control of the
// observations read, which orders the scope's observations by the moment they were observed.
const baseObservationsStatement = `
		select issue_key, field, value::text, observed_at
		from legion_observations
		where project = $1 and issue_key = any($2)
		order by observed_at, id
	`

// mainScopeObservationsStatement is metrics' readObservations statement at 70d2847f of
// cybermonklabs/legion (legion/metrics/population.go), frozen verbatim: main's read of every
// observation of every issue of a computation's scope, which main sends on every computation. It
// is the control of a warm page's read of the observations, which reads the rows its inputs added.
const mainScopeObservationsStatement = `
		select issue_key, field, value::text, observed_at
		from legion_observations
		where project = $1 and issue_key = any($2)
		order by issue_key, field, observed_at
	`

// baseIssuesPlansStatement is workflowstore.IssuesPlans' statement at fa1a7917 of
// cybermonklabs/legion (workflowstore/read.go), as it was sent, with the constants and
// PlanTuplesOf's term written in, frozen verbatim: the control of the plans read, which reads a
// node's `version` tuples once for each of its `tasks` tuples and counts the issue's plan tuples
// once for each row it answers.
const baseIssuesPlansStatement = `
		select t.to_id, n.id,
			n.attributes || coalesce(jsonb_build_object('tasks', v.to_id::jsonb), '{}'::jsonb)
				|| coalesce(jsonb_build_object('version', w.to_id::bigint), '{}'::jsonb),
			coalesce(v.at, n.made_at), (select count(*)
		from workflow_tuples part, lateral (select 1 from workflow_tuples v
			where v.from_kind = part.from_kind and v.from_id = part.from_id and v.to_kind = 'value'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = part.from_kind and r.from_id = part.from_id and r.to_kind <> 'value') tuples
		where part.to_kind = 'issue' and part.to_id = t.to_id and part.kind = 'part_of'
			and part.from_kind = 'plan' and part.asserted)
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id and v.kind = 'tasks'
			and v.to_kind = 'value' and v.asserted
		left join workflow_tuples w on w.from_kind = n.kind and w.from_id = n.id and w.kind = 'version'
			and w.to_kind = 'value' and w.asserted and w.at = v.at
		where t.to_kind = 'issue' and t.to_id = any($1) and t.kind = 'part_of'
			and t.from_kind = 'plan' and t.asserted
	`

// baseFiledIssuesStatement is metrics' readFiledIssues statement at fa1a7917 of
// cybermonklabs/legion (legion/metrics/population.go), frozen verbatim: the control of the read
// of the filed issues, which reads every event of each filed issue and keeps its `issue.created`
// by a session.
const baseFiledIssuesStatement = `
		select coalesce(events.issue_key, ''), events.created_at,
			coalesce(events.actor->>'id', ''), coalesce(events.payload->>'parent', ''),
			coalesce(events.payload->'ancestors', '[]'::jsonb)
		from events
		where events.issue_key = any($1)
			and events.type = 'issue.created'
			and events.actor->>'kind' = 'session'
		order by events.created_at, events.id
	`

// growingTables is every table a bounded read of a pass reads whose rows grow with the history of
// every project: the tables R1 holds each read to reading through an index keyed by the scope's
// issues, nodes or sessions, and within its row of the bound.
var growingTables = []string{
	"legion_observations", "workflow_tuples", "workflow_nodes", "events", "issue_sessions", "issues", "issue_facts", "issue_filings",
}

// implementedChild is the place of a tree's implemented child after its root, in the order
// legiontest's Seed writes a tree (treeIssue).
const implementedChild = 1

// allowance is one table's row of a read's bound: the rows it may read, and what they are, in the
// words of the plan's bound table, with the counts that make them.
type allowance struct {
	rows float64
	of   string
}

// rowsBound is one read's bound in rows read per growing table. A table it does not name is one
// the read may read no row of.
type rowsBound map[string]allowance

// add adds each of other's allowances to bound's own, for a read that sent more than one
// statement, each with a bound of its own.
func (bound rowsBound) add(other rowsBound) {
	for table, more := range other {
		held := bound[table]
		held.rows += more.rows
		held.of = strings.TrimPrefix(held.of+"; "+more.of, "; ")
		bound[table] = held
	}
}

// tracedPage is one page of a pass the test traced: the statements its pass sent (timedTracer),
// and the sessions the events of the page name, those of them whose title the page changed and
// the titles its events carry, each read from the page's events and none where it holds none.
//
// A warm page is one its process ran after a page that read every issue of its scope, so the
// process holds each issue's inputs (metrics.Kept): for it the test names the issues the page's
// inputs named (named), which alone the reads by issue may ask for, the head of
// legion_observations before the page's inputs were written (observedBefore), below which the
// read of the new observations may read nothing, and the project and the scope a computation
// that keeps nothing reads for the same keys (project, scope), which main's read of the
// observations takes in the control.
type tracedPage struct {
	name           string
	statements     []timedStatement
	sessions       []string
	retitled       []string
	titles         []string
	warm           bool
	named          []string
	observedBefore int64
	project        string
	scope          []string
}

// namedIssues is the issues the page's titles name, each once: what a page's titles give the
// pass to compute (legion.WorkerTitle).
func (page tracedPage) namedIssues() []string {
	named := []string{}
	for _, title := range page.titles {
		if worked, worker := legion.WorkerTitle(title); worker && !slices.Contains(named, worked.Issue) {
			named = append(named, worked.Issue)
		}
	}
	return named
}

// baseRun is a control: one base statement frozen at fa1a7917, with the arguments it runs with on
// the page's data, and whether it runs with events_issue_created_by_session,
// events_session_issue_created and issue_sessions_session dropped (explainControl).
type baseRun struct {
	statement string
	args      []any
	unindexed bool
}

// boundedRead is one read of the inventory: its name, how the test finds its statements among
// those a pass sent, its bound, computed from its scope and the rows that scope holds rather than
// from what its plan read, and its controls, the base's statement on the same data.
type boundedRead struct {
	name string
	// finds says how the read is found, for a page that sent none of it.
	finds string
	// sends reports whether a statement the page sent is one of the read's: by the tables it reads
	// and a predicate only the read holds, in the statement's compact text (compactSQL), or the
	// list of the page's sessions it is keyed by, so a rewrite of its text, its order or its arms
	// is still found.
	sends func(page tracedPage, compact string, args []any) bool
	// bound is the read's bound on the page, over the statements of it the page sent.
	bound func(t *testing.T, page tracedPage, sent []timedStatement) rowsBound
	// controls is the base's statements on the page's data, none for a read with no control.
	controls func(t *testing.T, page tracedPage, sent []timedStatement) []baseRun
	// cannotTell says why a control's plan cannot fail the check, "" where it can: the control is
	// then logged rather than held to failing.
	cannotTell func(t *testing.T, plan json.RawMessage) string
	// controlCannotTell names what the check cannot tell apart where a control passes it.
	controlCannotTell string
	// warmOnly is a read only a warm page sends: a cold page, whose process holds no input of its
	// scope, sends none of it and is not held to it.
	warmOnly bool
}

// compactSQL is statement in lower case with no whitespace at all, so a match of a table or a
// predicate does not turn on how a rewrite spaces it.
func compactSQL(statement string) string {
	return strings.Join(strings.Fields(strings.ToLower(statement)), "")
}

// argumentsOf is the arguments of a statement of the kind T, in order.
func argumentsOf[T any](args []any) []T {
	var found []T
	for _, arg := range args {
		if value, ok := arg.(T); ok {
			found = append(found, value)
		}
	}
	return found
}

// keyedBy reports whether one of a statement's arguments is the list sessions, in any order: a
// read of the page's sessions, or of its retitled ones, keyed by the list the page holds.
func keyedBy(args []any, sessions []string) bool {
	if len(sessions) == 0 {
		return false
	}
	want := slices.Sorted(slices.Values(sessions))
	return slices.ContainsFunc(argumentsOf[[]string](args), func(list []string) bool {
		return slices.Equal(slices.Compact(slices.Sorted(slices.Values(list))), slices.Compact(want))
	})
}

// scopeKeys is the key list a statement of a read of the scope binds: its []string argument, which
// a statement that binds the list more than once binds the same each time.
func scopeKeys(t *testing.T, read string, statement timedStatement) []string {
	t.Helper()
	lists := argumentsOf[[]string](statement.Args)
	if len(lists) == 0 || slices.ContainsFunc(lists[1:], func(list []string) bool { return !slices.Equal(list, lists[0]) }) {
		t.Fatalf("%s sent %q with %d key lists, and the test reads its scope from one: %v", read, statement.SQL, len(lists), statement.Args)
	}
	return lists[0]
}

// counted is the count statement answers with args on pool.
func counted(t *testing.T, pool *store.Pool, what, statement string, args ...any) float64 {
	t.Helper()
	var count int64
	if err := pool.QueryRow(t.Context(), statement, args...).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", what, err)
	}
	return float64(count)
}

// The predicates the reads are found by, in a statement's compact text (compactSQL): a read keyed
// by a list of issues, by a list of sessions' actor ids in events, by a list of sessions in
// issue_sessions, and by the rows after an id.
var (
	keyedByIssue      = regexp.MustCompile(`issue_key=any\(`)
	eventsBySession   = regexp.MustCompile(`actor->>'id'\)?=any\(`)
	pairsBySession    = regexp.MustCompile(`session_id=any\(`)
	observationsAfter = regexp.MustCompile(`fromlegion_observationswhereid>\$1orderbyidlimit\$2`)
)

// boundedReads is the inventory of the reads of a pass whose rows read grow with a growing table:
// the observations read of a warm page (observationsSince), the observations, plans and runs
// reads, sessionIssues and readFiledIssues, each with its bound.
func boundedReads(pool *store.Pool) []boundedRead {
	return []boundedRead{{
		name:     "observationsSince",
		finds:    "a statement of legion_observations keyed by `id > $1`, the rows written since the process's last computation",
		warmOnly: true,
		sends: func(_ tracedPage, compact string, _ []any) bool {
			return observationsAfter.MatchString(compact)
		},
		bound: func(t *testing.T, page tracedPage, sent []timedStatement) rowsBound {
			bound := rowsBound{}
			for _, statement := range sent {
				bound64 := argumentsOf[int64](statement.Args)
				if len(bound64) != 2 {
					t.Fatalf("observationsSince sent %q with %v, and the test reads one id and one limit from it", statement.SQL, statement.Args)
				}
				after, limit := bound64[0], bound64[1]
				if after < page.observedBefore {
					t.Errorf("observationsSince, %s: reads the rows after id %d, below %d, the newest observation before the page's inputs were written",
						page.name, after, page.observedBefore)
				}
				since := min(counted(t, pool, "the observations after the statement's id", `
					select count(*) from legion_observations where id > $1`, after), float64(limit))
				bound.add(rowsBound{"legion_observations": {since, fmt.Sprintf(
					"the %.0f rows written after id %d, at most its limit of %d, each once", since, after, limit)}})
			}
			return bound
		},
		controls: func(t *testing.T, page tracedPage, _ []timedStatement) []baseRun {
			if len(page.scope) == 0 {
				t.Fatalf("%s names no scope for main's read of the observations to take", page.name)
			}
			return []baseRun{{statement: mainScopeObservationsStatement, args: []any{page.project, page.scope}}}
		},
		controlCannotTell: "a read of the rows the page's inputs added from main's read of every observation of every issue of the scope",
	}, {
		name:  "observations",
		finds: "a statement of legion_observations keyed by `issue_key = any(...)`",
		sends: func(_ tracedPage, compact string, _ []any) bool {
			return strings.Contains(compact, "fromlegion_observations") && keyedByIssue.MatchString(compact)
		},
		bound: func(t *testing.T, _ tracedPage, sent []timedStatement) rowsBound {
			bound := rowsBound{}
			for _, statement := range sent {
				projects := argumentsOf[string](statement.Args)
				if len(projects) != 1 {
					t.Fatalf("observations sent %q with %d projects, and the test reads its project from one: %v", statement.SQL, len(projects), statement.Args)
				}
				keys := scopeKeys(t, "observations", statement)
				answer := counted(t, pool, "the scope's observations", `
					select count(*) from legion_observations where project = $1 and issue_key = any($2)`, projects[0], keys)
				bound.add(rowsBound{"legion_observations": {answer, fmt.Sprintf(
					"the %.0f rows of the answer, every observation of the %d issues of the scope of %s, each once", answer, len(keys), projects[0])}})
			}
			return bound
		},
		controls: func(_ *testing.T, page tracedPage, sent []timedStatement) []baseRun {
			if page.name != admissionPage {
				return nil
			}
			runs := []baseRun{}
			for _, statement := range sent {
				runs = append(runs, baseRun{statement: baseObservationsStatement, args: statement.Args})
			}
			return runs
		},
		cannotTell: func(t *testing.T, plan json.RawMessage) string {
			read := []string{}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index == "legion_observations_project_observed_at" {
					return ""
				}
				if node.Relation == "legion_observations" || strings.HasPrefix(node.Index, "legion_observations") {
					read = append(read, node.String())
				}
			}
			return fmt.Sprintf("it reads legion_observations by %s and not by legion_observations_project_observed_at, the "+
				"plan production takes for the admission page's values, which reads the project's rows in time order: "+
				"reading the scope's rows by their issue, it is within the bound, and RequireControlFails fails a control that passes",
				strings.Join(read, ", "))
		},
		controlCannotTell: "a read of the scope's observations from one of the project's whole range",
	}, {
		name:  "plans",
		finds: "a statement of workflow_nodes naming the plan nodes (`from_kind = 'plan'`) over a key list",
		sends: func(_ tracedPage, compact string, args []any) bool {
			return strings.Contains(compact, "workflow_nodes") && strings.Contains(compact, "from_kind='plan'") &&
				len(argumentsOf[[]string](args)) > 0
		},
		bound: func(t *testing.T, _ tracedPage, sent []timedStatement) rowsBound {
			bound := rowsBound{}
			for _, statement := range sent {
				keys := scopeKeys(t, "plans", statement)
				parts, nodes, values, tuples := nodeCounts(t, pool, workflowstore.KindPlan, keys)
				bound.add(rowsBound{
					"workflow_tuples": {2*parts + values + tuples, fmt.Sprintf(
						"the %.0f part_of tuples of the scope's plan nodes, their %.0f tasks and version tuples once, and per key one probe of "+
							"workflow_tuples_inbound with its %.0f part_of tuples and the %.0f tuples of its plan nodes once", parts, values, parts, tuples)},
					"workflow_nodes": {nodes, fmt.Sprintf("the %.0f plan nodes answered, each once", nodes)},
				})
			}
			return bound
		},
		controls: func(t *testing.T, _ tracedPage, sent []timedStatement) []baseRun {
			runs := []baseRun{}
			for _, statement := range sent {
				runs = append(runs, baseRun{statement: baseIssuesPlansStatement, args: []any{scopeKeys(t, "plans", statement)}})
			}
			return runs
		},
		controlCannotTell: "a read of each plan node's tuples once from one that reads a node's version tuples for each of its tasks tuples and counts the issue's tuples for each row",
	}, {
		name:  "runs",
		finds: "a statement of workflow_nodes naming the step nodes (`from_kind = 'step'`) over a key list",
		sends: func(_ tracedPage, compact string, args []any) bool {
			return strings.Contains(compact, "workflow_nodes") && strings.Contains(compact, "from_kind='step'") &&
				!strings.Contains(compact, "from_kind='plan'") && len(argumentsOf[[]string](args)) > 0
		},
		bound: func(t *testing.T, _ tracedPage, sent []timedStatement) rowsBound {
			bound := rowsBound{}
			for _, statement := range sent {
				keys := scopeKeys(t, "runs", statement)
				parts, nodes, _, tuples := nodeCounts(t, pool, workflowstore.KindStep, keys)
				bound.add(rowsBound{
					"workflow_tuples": {parts + tuples, fmt.Sprintf(
						"the %.0f part_of tuples of the scope's step nodes, one per run answered, and the %.0f tuples of the runs answered, each once", parts, tuples)},
					"workflow_nodes": {nodes, fmt.Sprintf("the %.0f runs answered, each once", nodes)},
				})
			}
			return bound
		},
	}, {
		name: "sessionIssues",
		finds: "a statement of events reading `issue.created`, keyed by the session actor's id (`actor ->> 'id' = any(...)`) or by the page's sessions, " +
			"or of issue_sessions keyed by `session_id = any(...)` or by the page's retitled sessions",
		sends: func(page tracedPage, compact string, args []any) bool {
			return (strings.Contains(compact, "events") && strings.Contains(compact, "'issue.created'") &&
				(eventsBySession.MatchString(compact) || keyedBy(args, page.sessions))) ||
				(strings.Contains(compact, "issue_sessions") && (pairsBySession.MatchString(compact) || keyedBy(args, page.retitled)))
		},
		bound: func(t *testing.T, page tracedPage, _ []timedStatement) rowsBound {
			filings := counted(t, pool, "the filings of the page's sessions", `
				select count(*) from events
				where actor ->> 'kind' = 'session' and actor ->> 'id' = any($1) and type = 'issue.created' and issue_key is not null`,
				page.sessions)
			pairs := counted(t, pool, "the issues the retitled sessions wrote on", `
				select count(*) from (
					select distinct actor ->> 'id', issue_key from events
					where actor ->> 'kind' = 'session' and actor ->> 'id' = any($1) and issue_key is not null) pair`,
				page.retitled)
			named := float64(len(page.namedIssues()))
			return rowsBound{
				"events": {filings, fmt.Sprintf("the %.0f issue.created events of the page's %d sessions, one per filing answered", filings, len(page.sessions))},
				"issue_sessions": {pairs, fmt.Sprintf(
					"the %.0f issues the page's %d retitled sessions wrote on, one row each", pairs, len(page.retitled))},
				"issues": {pairs + named, fmt.Sprintf(
					"one probe for each of the %.0f issues the retitled sessions wrote on and the %.0f issues the page's titles name", pairs, named)},
				"issue_facts":   {pairs, fmt.Sprintf("one probe for each of the %.0f issues the retitled sessions wrote on", pairs)},
				"issue_filings": {filings, fmt.Sprintf("one probe for each of the %.0f filings answered", filings)},
			}
		},
		controls: func(_ *testing.T, page tracedPage, _ []timedStatement) []baseRun {
			return []baseRun{{statement: baseSessionIssuesStatement, args: []any{page.sessions, page.namedIssues(), page.retitled}}}
		},
		controlCannotTell: "a read of the sessions' filings and the retitled sessions' issues from one of every event of every session of the page",
	}, {
		name:  "readFiledIssues",
		finds: "a statement of events keyed by `issue_key = any(...)` reading `issue.created`",
		sends: func(_ tracedPage, compact string, _ []any) bool {
			return strings.Contains(compact, "fromevents") && strings.Contains(compact, "'issue.created'") && keyedByIssue.MatchString(compact)
		},
		bound: func(t *testing.T, _ tracedPage, sent []timedStatement) rowsBound {
			bound := rowsBound{}
			for _, statement := range sent {
				keys := scopeKeys(t, "readFiledIssues", statement)
				filed := counted(t, pool, "the filed issues' filings", `
					select count(*) from events
					where issue_key = any($1) and type = 'issue.created' and actor ->> 'kind' = 'session'`, keys)
				bound.add(rowsBound{"events": {filed, fmt.Sprintf(
					"the %.0f issue.created events by a session of the %d filed issues, one per filed issue answered", filed, len(keys))}})
			}
			return bound
		},
		controls: func(t *testing.T, _ tracedPage, sent []timedStatement) []baseRun {
			runs := []baseRun{}
			for _, statement := range sent {
				runs = append(runs, baseRun{statement: baseFiledIssuesStatement, args: []any{scopeKeys(t, "readFiledIssues", statement)}, unindexed: true})
			}
			return runs
		},
		controlCannotTell: "a read of each filed issue's filing from one of every event of each filed issue",
	}}
}

// readNamed is the read of reads named name, and fails the test where reads holds none.
func readNamed(t *testing.T, reads []boundedRead, name string) boundedRead {
	t.Helper()
	at := slices.IndexFunc(reads, func(read boundedRead) bool { return read.name == name })
	if at < 0 {
		t.Fatalf("the bounded reads hold no read named %s", name)
	}
	return reads[at]
}

// sentRead is the statements of read among those page sent (boundedRead.sends), in the order the
// page sent them.
func sentRead(page tracedPage, read boundedRead) []timedStatement {
	return slices.DeleteFunc(slices.Clone(page.statements), func(statement timedStatement) bool {
		return !read.sends(page, compactSQL(statement.SQL), statement.Args)
	})
}

// nodeCounts is what the nodes of kind nodeKind of the issues keys hold: their part_of tuples into
// those issues, the nodes, the nodes' `tasks` and `version` value tuples, and every tuple of the
// nodes, value tuples and relations alike, as workflowstore's issueTuplesOf counts them.
func nodeCounts(t *testing.T, pool *store.Pool, nodeKind string, keys []string) (parts, nodes, values, tuples float64) {
	t.Helper()
	var p, n, v, all int64
	if err := pool.QueryRow(t.Context(), `
		with part as (
			select from_kind, from_id from workflow_tuples
			where to_kind = 'issue' and to_id = any($1) and kind = 'part_of' and from_kind = $2 and asserted
		), node as (select distinct from_kind, from_id from part)
		select (select count(*) from part),
			(select count(*) from workflow_nodes n join node on n.kind = node.from_kind and n.id = node.from_id),
			(select count(*) from workflow_tuples v join node on v.from_kind = node.from_kind and v.from_id = node.from_id
				where v.kind in ('tasks', 'version') and v.to_kind = 'value' and v.asserted),
			(select count(*) from workflow_tuples v join node on v.from_kind = node.from_kind and v.from_id = node.from_id)
	`, keys, nodeKind).Scan(&p, &n, &v, &all); err != nil {
		t.Fatalf("count the %s nodes of %d issues: %v", nodeKind, len(keys), err)
	}
	return float64(p), float64(n), float64(v), float64(all)
}

// rowsRead is the rows plan read of each table (explaintest.ScanReads), leaving out the Bitmap
// Index Scan that is a Bitmap Heap Scan's one bitmap: the heap scan reads every row that index scan
// found, and what its recheck and its filter removed, so its read is the read of the table, and
// counting both would count each row twice. Beside each table's rows it answers their slack: a
// plan prints a node's rows as the mean of its loops to two decimals, so loops times that mean is
// off by up to half a hundredth a loop, which a bound of whole rows allows.
func rowsRead(t testing.TB, plan json.RawMessage) (read, slack map[string]float64) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	read, slack = map[string]float64{}, map[string]float64{}
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Node.Type == "Bitmap Index Scan" && scan.Node.Parent >= 0 && nodes[scan.Node.Parent].Type == "Bitmap Heap Scan" {
			continue
		}
		read[scan.Relation] += scan.RowsRead
		slack[scan.Relation] += 0.005 * scan.Node.Loops
	}
	return read, slack
}

// planReads is the rows plans read of each table and their slack (rowsRead), each summed over
// every plan.
func planReads(t testing.TB, plans []json.RawMessage) (total, slack map[string]float64) {
	t.Helper()
	total, slack = map[string]float64{}, map[string]float64{}
	for _, plan := range plans {
		read, rounding := rowsRead(t, plan)
		for table, rows := range read {
			total[table] += rows
			slack[table] += rounding[table]
		}
	}
	return total, slack
}

// requireWithinBound holds the plans of one read's statements on one page, under one plan, to R1:
// no scan of a growing table that no index condition keys (explaintest.ScansWithoutIndexCondOf),
// and the rows read of each growing table, over every statement of the read, at most its row of
// bound. Every failure goes through t.Errorf and its first line names the read, so
// explaintest.RequireControlFails can hold the same check to failing a control.
func requireWithinBound(t testing.TB, read, where string, plans []json.RawMessage, bound rowsBound) map[string]float64 {
	t.Helper()
	outlines := ""
	for _, plan := range plans {
		outlines += "\n" + explaintest.Outline(t, plan)
		for _, table := range growingTables {
			if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, table); len(unkeyed) > 0 {
				t.Errorf("%s, %s: reads %s with no index condition (%s):%s", read, where, table, strings.Join(unkeyed, "; "), "\n"+explaintest.Outline(t, plan))
			}
		}
	}
	total, slack := planReads(t, plans)
	for _, table := range growingTables {
		allowed, named := bound[table]
		if !named {
			allowed.of = "it reads no row of it"
		}
		if total[table] > allowed.rows+slack[table] {
			t.Errorf("%s, %s: reads %.0f rows of %s, over its bound of %.0f (%s):%s", read, where, total[table], table, allowed.rows, allowed.of, outlines)
		}
	}
	return total
}

// planMode is one of the two plans a read is held under: the plan for its values, or the generic
// plan a cached statement settles on.
type planMode struct {
	name    string
	generic bool
}

var planModes = []planMode{{"under the plan for its values", false}, {"under the generic plan", true}}

// explainer explains a statement with its arguments under a plan mode and names each prepared
// statement of a generic plan apart. Small fixtures disable sequential scans; farm measurements
// set ownSettings to observe the production-shaped planner's own choice.
type explainer struct {
	t        *testing.T
	prepared int
	// ownSettings leaves the planner's settings unchanged for the seeded farm measurements.
	// Its zero value keeps the small-fixture tests' sequential scans disabled.
	ownSettings bool
}

// explain is statement's analyzed plan with args under mode, in a transaction of db that is rolled
// back: the plan for its values (explaintest.AnalyzedPlan), or the generic plan, prepared on
// session (explaintest.AnalyzedGenericPlan).
func (e *explainer) explain(mode planMode, db explaintest.Beginner, session explaintest.Session, statement string, args []any) json.RawMessage {
	e.t.Helper()
	if !mode.generic {
		if e.ownSettings {
			return explaintest.AnalyzedPlanUnder(e.t, e.t.Context(), db, statement, nil, args...)
		}
		plan, _ := explaintest.AnalyzedPlan(e.t, e.t.Context(), db, statement, args...)
		return plan
	}
	e.prepared++
	name := fmt.Sprintf("pass_read_%d", e.prepared)
	parameters, literals := benchtime.PreparedArguments(e.t, name, args...)
	if e.ownSettings {
		return explaintest.AnalyzedGenericPlan(e.t, e.t.Context(), session, name, statement, parameters, literals)
	}
	return explaintest.AnalyzedGenericPlan(e.t, e.t.Context(), session, name, statement, parameters, literals, "set local enable_seqscan = off")
}

const (
	narrowPage        = "the narrow page"
	admissionPage     = "the admission page"
	warmNarrowPage    = "the warm narrow page"
	warmAdmissionPage = "the warm admission page"
)

// TestEachGrowingTableReadOfAPassStaysWithinItsBound (R1, and readFiledIssues under R3): the
// inventory of the reads of a Legion facts pass that read a growing table (boundedReads: the
// observations read of a warm page, the observations, plans and runs reads, sessionIssues and
// readFiledIssues). The facts rig (legiontest.Seed) writes LEGION's two trees, its planned tree and
// its checked tree, with the filings of each; the first tree's issues get plans of several
// versions and runs of their own, and its root's architect and its open child's implementer write
// beside them on another project. Beside that history stand LEGION's other issues, closed and in
// no tree with an open row, and the project OTHER: their observations, plan nodes, runs, filings
// and session events outnumber the admission page's ten to one, which the test checks once the
// scope is known. After a whole read and `analyze`, the consumer runs four traced pages
// (timedTracer):
//
//   - the narrow page, an event of the first tree's open child beside an event of its root's
//     architect under a new title, so the worked arm of sessionIssues is sent; the whole read
//     before it leaves the process holding no input of the project, so the page reads cold;
//   - the admission page, a move of LEGION's admission block, which states every open row with
//     its tree, in a process started again (restart), which holds no input, so it reads cold too;
//   - the warm narrow page, the open child's implementer writing again and a claim of its
//     implemented sibling moving, after the admission page read every issue of the tree;
//   - the warm admission page, another move of the block, which names no issue.
//
// Each read is found among the statements a page sent by the tables it reads and a predicate only
// it holds (boundedRead.sends), and the test fails naming each read a page did not send:
// sessionIssues is the events page's read, so a page that holds no event sends none, and a warm
// page sends no read by issue of an issue its inputs did not name, so it may send none of those
// either. Each statement found is explained with the arguments it was sent with, under the plan
// for its values and under the generic plan, both with sequential scans off, and held to no scan
// of a growing table with no index condition and to its rows read per table within the read's row
// of the bound, which is computed from the read's scope by the test's own counts.
//
// A warm page is held to more (requireWarm): it sends the read of the observations written since
// the process's last computation, which reads no row at or below the newest observation before
// the page's inputs (observationsSince); it sends no read of a scope's whole observations; and
// each read by issue it sends asks only for the issues its inputs named.
//
// Each read but runs has a control, its statement at fa1a7917 on the same data
// (explaintest.RequireControlFails): it must fail the check for plans, sessionIssues and
// readFiledIssues, readFiledIssues' with events_issue_created_by_session,
// events_session_issue_created and issue_sessions_session dropped. The observations
// control runs at the admission page alone, and only where the base's plan there takes
// legion_observations_project_observed_at, the plan production takes for that page's values;
// otherwise the test logs which plan the base took and why the control cannot tell. The control of
// a warm page's observations read is main's read of every observation of the scope a cold page of
// the same keys reads (mainScopeObservationsStatement), which must fail the warm page's bound.
func TestEachGrowingTableReadOfAPassStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	fixture := legiontest.Seed(t, database.Pool, legiontest.Spec{
		Project: "LEGION", Trees: 2, Now: now, Queued: true, Merged: true, Filings: true, PlannedTree: true, CheckedTree: true,
	})
	run := startConsumer(history{database: database, fixture: fixture, now: now}, testBuild, now)
	root, implemented, open := treeIssue(fixture, 0, 0), treeIssue(fixture, 0, implementedChild), treeIssue(fixture, 0, openChild)
	architect, implementer := legiontest.SessionActor("architect", root), legiontest.SessionActor("implementer", open)
	architectSession, implementerSession := actorID(t, architect), actorID(t, implementer)
	treeStart := now.Add(-60 * time.Hour)

	// The first tree's plans and runs, so the narrow page's plans and runs reads answer rows: a
	// plan of three versions and one of a second run for the implemented child, a plan of two
	// versions for the open child and a default plan for the root, two runs of the implemented
	// child and one of the open child.
	writeRuns(t, database.Pool, fixture.Project, []plannedRun{
		{issue: implemented, generation: 1, versions: 3, at: treeStart.Add(4 * time.Hour), runs: 2},
		{issue: implemented, generation: 2, at: treeStart.Add(18 * time.Hour)},
		{issue: open, generation: 1, versions: 2, at: treeStart.Add(12 * time.Hour), runs: 1},
		{issue: root, generation: 1, at: treeStart.Add(time.Hour)},
	})

	// LEGION's other issues and the project OTHER, ten times the pages' rows and more.
	run.exec(t, "write the project OTHER", `insert into projects (key, name, default_assignee) values ('OTHER', 'OTHER', 'alice')`)
	otherStart := now.Add(-100 * time.Hour)
	for _, other := range []struct {
		project string
		first   int
	}{{fixture.Project, 101}, {"OTHER", 1}} {
		writeOtherIssues(t, run, other.project, other.first, otherIssues, otherStart)
		var planned []plannedRun
		for number := other.first; number < other.first+otherIssues; number += 2 {
			issue := fmt.Sprintf("%s-%d", other.project, number)
			planned = append(planned,
				plannedRun{issue: issue, generation: 1, at: otherStart.Add(time.Duration(number) * time.Minute)},
				plannedRun{issue: issue, generation: 2, versions: 2, at: otherStart.Add(time.Duration(number)*time.Minute + time.Hour), runs: 1})
		}
		writeRuns(t, database.Pool, other.project, planned)
	}
	// The two sessions of the narrow page write 60 events each on five even issues of OTHER past
	// its filers' issues, which carry no Legion phase work and so no stored row: events of the
	// page's sessions on issues their answer does not hold.
	for _, actor := range []string{architect, implementer} {
		run.exec(t, "write a session's events on OTHER", `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select issue, coalesce((select max(seq) from events where issue_key = issue), 0)
				+ row_number() over (partition by issue order by g), 'comment.created', $1::jsonb, '{}'::jsonb, false,
				$2::timestamptz + g * interval '1 second'
			from generate_series(1, 60) as g,
				lateral (select 'OTHER-' || ($3::int + 2 * (1 + g % 5)) as issue) chosen`, actor, otherStart.Add(50*time.Hour), otherFilers)
	}

	// The daemon's admission block, in which the first tree's open child waits on its implemented
	// sibling; the admission page moves it to the waiting line.
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{
		Blocked: []legion.BlockedIssue{{Issue: open, BlockedBy: []string{implemented}}},
	}, now.Add(-time.Hour))

	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of every project changed no row")
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), run.database.Pool, `analyze`); err != nil {
		t.Fatalf("analyze the database: %v", err)
	}

	// The narrow page: the open child's implementer writes under its title, and the root's
	// architect under a title that names the implemented child.
	run.at = run.at.Add(time.Minute)
	before := run.head(t, `select coalesce(max(id), 0) from events`)
	run.writeEvent(t, open, "implementer", "comment.created", `{}`, run.at.Add(-40*time.Second))
	run.writeEventAs(t, root, sessionActorJSON(architectSession, "Legion architect · "+implemented), "comment.created", `{}`,
		run.at.Add(-20*time.Second))
	narrow := tracePage(t, run, narrowPage)
	narrow.sessions, narrow.retitled, narrow.titles = pageSessions(t, run.database.Pool, before)
	if want := []string{architectSession, implementerSession}; !slices.Equal(narrow.sessions, slices.Sorted(slices.Values(want))) ||
		!slices.Equal(narrow.retitled, []string{architectSession}) {
		t.Fatalf("the narrow page names the sessions %v, %v of them retitled, and the test wrote %v with %s retitled",
			narrow.sessions, narrow.retitled, want, architectSession)
	}

	// The admission page: the block moves the open child to the waiting line, in a process that
	// started again and so holds no input of any issue.
	run.at = run.at.Add(time.Minute)
	run.restart()
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{Waiting: []string{open}}, run.at)
	admission := tracePage(t, run, admissionPage)

	reads := boundedReads(database.Pool)
	requireTenToOne(t, database.Pool, fixture.Project, admission, readNamed(t, reads, "observations"))

	// The warm narrow page: the admission page read every issue of the first tree, its open child
	// among the open rows, so the process holds them all. The open child's implementer writes
	// again under its own title, which names the open child alone, and the implemented sibling's
	// claim moves, which names no read by issue at all.
	warmNarrow := warmPage(t, run, warmNarrowPage, []string{open}, observedScope(t, narrow, reads), func() {
		run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-30*time.Second))
		run.observe(t, implemented, legion.ClaimFieldPrefix+"implementer", "working", run.at.Add(-10*time.Second))
	})
	// The warm admission page: the block moves the open child back to waiting on its sibling, which
	// states every open row with its tree again and names no issue.
	warmAdmission := warmPage(t, run, warmAdmissionPage, nil, observedScope(t, admission, reads), func() {
		run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{
			Blocked: []legion.BlockedIssue{{Issue: open, BlockedBy: []string{implemented}}},
		}, run.at)
	})

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()
	explain := &explainer{t: t}
	for _, page := range []tracedPage{narrow, admission, warmNarrow, warmAdmission} {
		for _, read := range reads {
			checkRead(t, explain, database.Pool, connection, page, read)
		}
		if page.warm {
			requireWarm(t, page)
		}
	}
}

// warmPage moves the consumer's clock a minute on, runs write, which writes the page's inputs, and
// traces the pass after it (tracePage), as a warm page whose inputs named the issues named and
// whose keys a computation that keeps nothing reads as scope (tracedPage).
func warmPage(t *testing.T, run *consumer, name string, named, scope []string, write func()) tracedPage {
	t.Helper()
	run.at = run.at.Add(time.Minute)
	observedBefore := run.head(t, `select coalesce(max(id), 0) from legion_observations`)
	before := run.head(t, `select coalesce(max(id), 0) from events`)
	write()
	page := tracePage(t, run, name)
	page.sessions, page.retitled, page.titles = pageSessions(t, run.database.Pool, before)
	page.warm, page.named, page.observedBefore, page.project, page.scope = true, named, observedBefore, run.fixture.Project, scope
	return page
}

// observedScope is the keys of the read of a scope's whole observations page sent, which a cold
// page sends once: the scope a computation that keeps nothing reads.
func observedScope(t *testing.T, page tracedPage, reads []boundedRead) []string {
	t.Helper()
	sent := sentRead(page, readNamed(t, reads, "observations"))
	if len(sent) != 1 {
		t.Fatalf("%s sent %d reads of a scope's whole observations, and the test takes the scope from one", page.name, len(sent))
	}
	return scopeKeys(t, "observations", sent[0])
}

// keyedReads is each read of a computation that asks for issues by key (`issue_key = any(...)`, or
// the issues of a workflow node), by the table it reads, in a statement's compact text: the reads
// whose inputs a process keeps for each issue (metrics.Kept). readFiledIssues, the read of the
// filed issues' `issue.created`, is no such read: the filings are computed from the events
// themselves on every pass.
var keyedReads = []struct {
	name string
	is   func(compact string) bool
}{
	{"a scope's whole observations", func(compact string) bool {
		return strings.Contains(compact, "fromlegion_observations") && keyedByIssue.MatchString(compact)
	}},
	{"issue_sessions by issue (role events, phase work)", func(compact string) bool {
		return strings.Contains(compact, "fromissue_sessions") && keyedByIssue.MatchString(compact)
	}},
	{"events by issue (status marks, ask turns)", func(compact string) bool {
		return strings.Contains(compact, "fromevents") && keyedByIssue.MatchString(compact) && !strings.Contains(compact, "'issue.created'")
	}},
	{"handoffs by issue", func(compact string) bool {
		return strings.Contains(compact, "fromhandoffs") && keyedByIssue.MatchString(compact)
	}},
	{"merge times by issue", func(compact string) bool {
		return strings.Contains(compact, "fromdelivery_pull_requests") && keyedByIssue.MatchString(compact)
	}},
	{"plans and runs by issue", func(compact string) bool {
		return strings.Contains(compact, "workflow_nodes") &&
			(strings.Contains(compact, "from_kind='plan'") || strings.Contains(compact, "from_kind='step'"))
	}},
}

// requireWarm holds a warm page to what a process that holds its issues' inputs reads: no read of
// a scope's whole observations, since no input of a page takes an issue's observations away from
// the process (the read of the rows written since carries them), and each other read by issue
// (keyedReads) for the issues its inputs named alone.
func requireWarm(t *testing.T, page tracedPage) {
	t.Helper()
	for _, statement := range page.statements {
		compact := compactSQL(statement.SQL)
		for at, read := range keyedReads {
			if !read.is(compact) {
				continue
			}
			keys := scopeKeys(t, read.name, statement)
			if at == 0 {
				t.Errorf("%s: sends a read of %s for %d issues (%v), and the process holds the observations of every issue of its scope: %s",
					page.name, read.name, len(keys), keys, statement.SQL)
				continue
			}
			if extra := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return slices.Contains(page.named, key) }); len(extra) > 0 {
				t.Errorf("%s: a read of %s asks for %d issues the page's inputs did not name (%v), where its inputs named %v: %s",
					page.name, read.name, len(extra), extra, page.named, statement.SQL)
			}
		}
	}
}

// otherIssues is how many issues of each project stand beside the pages' trees: LEGION's other
// issues and OTHER's.
const otherIssues = 120

// actorID is the session id of an actor's JSON.
func actorID(t *testing.T, actor string) string {
	t.Helper()
	var parsed struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(actor), &parsed); err != nil || parsed.ID == "" {
		t.Fatalf("read the session of %s: %v", actor, err)
	}
	return parsed.ID
}

// plannedRun is one run of an issue as the daemon writes it (workflowstore.PutPlan, PutStep): its
// plan of generation, a default plan where versions is 0 and versions versions of the owner's
// document otherwise, an hour apart from at, and runs runs of its steps, each started a minute
// after the one before it from its plan's newest version and ended an hour after its start.
type plannedRun struct {
	issue      string
	generation int64
	versions   int
	at         time.Time
	runs       int
}

// writeRuns writes each run's plan and steps as the project's daemon writes them, in one
// transaction.
func writeRuns(t *testing.T, pool *store.Pool, project string, planned []plannedRun) {
	t.Helper()
	ctx := t.Context()
	daemon := model.Actor{Kind: "session", ID: ciphertoken.LegionDaemonSessionPrefix + project}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, one := range planned {
			id, document := uuid.NewString(), uuid.NewString()
			write := workflowstore.PlanWrite{
				ID: id, Issue: one.issue, Project: &project, Generation: new(one.generation), Source: new(workflowstore.PlanSourceDefault),
				Tasks: []workflowstore.PlanTask{{ID: "work", Steps: []string{"implementer", "reviewer", "acceptance:owner"}}},
			}
			at := one.at
			if _, _, err := workflowstore.PutPlan(ctx, tx, write, daemon, at); err != nil {
				return err
			}
			for version := 1; version <= one.versions; version++ {
				at = one.at.Add(time.Duration(version) * time.Hour)
				write.Source, write.Document = new(workflowstore.PlanSourceOwner), workflowstore.PlanDocument{ArtifactID: document, Version: version}
				write.Tasks = []workflowstore.PlanTask{{ID: "work", Steps: versionSteps[(version-1)%len(versionSteps)]}}
				if _, _, err := workflowstore.PutPlan(ctx, tx, write, daemon, at); err != nil {
					return err
				}
			}
			for place := 1; place <= one.runs; place++ {
				started, ended := at.Add(time.Duration(place)*time.Minute), at.Add(time.Duration(place)*time.Minute+time.Hour)
				step := workflowstore.StepWrite{
					ID: uuid.NewString(), Issue: one.issue, Project: &project, Task: new("work"), Place: new(place),
					Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Generation: new(one.generation), StartedAt: &started,
				}
				if _, _, err := workflowstore.PutStep(ctx, tx, step, daemon, started); err != nil {
					return err
				}
				step.StartedAt, step.Result, step.EndedAt = nil, new(workflowstore.ResultPassed), &ended
				if _, _, err := workflowstore.PutStep(ctx, tx, step, daemon, ended); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write the plans and runs of %d runs of %s: %v", len(planned), project, err)
	}
}

// versionSteps is the steps of each version of an owner's plan writeRuns writes, in turn, so each
// version holds tasks of its own.
var versionSteps = [][]string{
	{"implementer", "reviewer"},
	{"implementer", "tester", "reviewer"},
	{"planner", "implementer", "tester", "reviewer"},
}

// otherFilers is how many Legion sessions file the other issues of a project, each titled for one
// of the project's first otherFilers other issues, which its filings make phase work.
const otherFilers = 12

// writeOtherIssues writes count closed issues of project from the number first, each a root of
// no tree with an open row, from start: each filed by one of otherFilers Legion sessions of the
// project, each odd one worked by its own implementer's session, each with six events of 30
// sessions that roam the project, closed by a person, and 27 observations of three fields.
func writeOtherIssues(t *testing.T, run *consumer, project string, first, count int, start time.Time) {
	t.Helper()
	last := first + count - 1
	run.exec(t, "write the other issues of "+project, `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at, closed_at, last_seq)
		select $1 || '-' || n, $1, n, 'Another issue ' || n, 'done', lpad(n::text, 8, '0'), '{"kind":"user","id":"alice"}'::jsonb,
			$4::timestamptz + n * interval '1 minute', $4::timestamptz + interval '2 days', 10
		from generate_series($2::int, $3::int) as n`, project, first, last, start)
	run.exec(t, "write the events of the other issues of "+project, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1 || '-' || n, s,
			case when s = 1 then 'issue.created' when s = 10 then 'issue.closed' else 'comment.created' end,
			case
				when s = 1 then jsonb_build_object('kind', 'session', 'id', 's-filer-' || $1 || '-' || filer,
					'origin', jsonb_build_object('session_title', 'Legion implementer · ' || $1 || '-' || filer))
				when s in (2, 3) and n % 2 = 1 then jsonb_build_object('kind', 'session', 'id', 's-implementer-' || $1 || '-' || n,
					'origin', jsonb_build_object('session_title', 'Legion implementer · ' || $1 || '-' || n))
				when s between 4 and 9 then jsonb_build_object('kind', 'session', 'id', 's-roamer-' || $1 || '-' || (n + s) % 30,
					'origin', jsonb_build_object('session_title', 'Legion reviewer · ' || $1 || '-' || $2::int))
				else '{"kind":"user","id":"alice"}'::jsonb
			end,
			case when s = 1 then '{"status":"triage"}'::jsonb when s = 10 then '{"status":"done"}'::jsonb else '{}'::jsonb end,
			false, $4::timestamptz + n * interval '1 minute' + s * interval '1 second'
		from generate_series($2::int, $3::int) as n, generate_series(1, 10) as s,
			lateral (select $2::int + (n - $2::int) % $5::int as filer) filed`, project, first, last, start, otherFilers)
	run.exec(t, "observe the other issues of "+project, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select $1, $1 || '-' || n, observed.field, observed.value, $4::timestamptz + n * interval '1 minute' + m * interval '1 second'
		from generate_series($2::int, $3::int) as n, generate_series(1, 9) as m,
			lateral (values
				('phase', to_jsonb((array['implementing', 'testing', 'reviewing'])[1 + m % 3])),
				('claim.implementer', to_jsonb((array['working', 'idle'])[1 + m % 2])),
				('slot', to_jsonb(m % 4))) as observed(field, value)`, project, first, last, start)
}

// tracePage runs one pass of the consumer on a pool a fresh timedTracer traces, and answers
// the page with every statement it sent.
func tracePage(t *testing.T, run *consumer, name string) tracedPage {
	t.Helper()
	tracer := &timedTracer{}
	run.deps.Pool = storetest.Traced(t, run.database.Pool, tracer, nil)
	run.pass(t)
	run.deps.Pool = run.database.Pool
	page := tracedPage{name: name, statements: tracer.Statements()}
	t.Logf("%s sent %d statements", name, len(page.statements))
	return page
}

// pageSessions is the sessions the events after the event before name, sorted; those of them whose
// title those events changed, sorted: each whose events carry a title other than the title of its
// newest titled event at or before before, or more than one title, or a title where none of its
// events before carried one; and the titles those events carry, sorted.
func pageSessions(t *testing.T, pool *store.Pool, before int64) (sessions, retitled, titles []string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select session, array_agg(distinct title) filter (where title <> ''), (
			select earlier.actor -> 'origin' ->> 'session_title' from events earlier
			where earlier.actor ->> 'kind' = 'session' and earlier.actor ->> 'id' = session and earlier.id <= $1
				and coalesce(earlier.actor -> 'origin' ->> 'session_title', '') <> ''
			order by earlier.created_at desc, earlier.id limit 1)
		from (
			select actor ->> 'id' as session, coalesce(actor -> 'origin' ->> 'session_title', '') as title
			from events where id > $1 and actor ->> 'kind' = 'session' and coalesce(actor ->> 'id', '') <> '') page
		group by session
		order by session`, before)
	if err != nil {
		t.Fatalf("read the page's sessions: %v", err)
	}
	var session string
	var carried []string
	var earlier *string
	if _, err := pgx.ForEachRow(rows, []any{&session, &carried, &earlier}, func() error {
		sessions = append(sessions, session)
		titles = append(titles, carried...)
		if len(carried) > 0 && (earlier == nil || len(carried) != 1 || carried[0] != *earlier) {
			retitled = append(retitled, session)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the page's sessions: %v", err)
	}
	slices.Sort(titles)
	return sessions, retitled, slices.Compact(titles)
}

// requireTenToOne fails the test unless the rows outside the admission page's scope, the keys its
// observations read asks for, outnumber the rows of that scope ten to one in each table a bounded
// read reads by the scope: the observations, the plan nodes, the runs, the filings and the
// session events. The narrow page's scope is one tree of it.
func requireTenToOne(t *testing.T, pool *store.Pool, project string, admission tracedPage, observations boundedRead) {
	t.Helper()
	var keys []string
	for _, statement := range sentRead(admission, observations) {
		keys = scopeKeys(t, observations.name, statement)
	}
	if len(keys) == 0 {
		t.Fatalf("%s sent no observations read, whose keys are the scope the fixture is weighed against", admissionPage)
	}
	for _, part := range []struct {
		what, statement string
		args            []any
	}{
		{"observations", `
			select count(*) filter (where project = $2 and issue_key = any($1)),
				count(*) filter (where not (project = $2 and issue_key = any($1)))
			from legion_observations`, []any{keys, project}},
		{"plan nodes", `
			select count(*) filter (where to_id = any($1)), count(*) filter (where to_id <> all($1))
			from workflow_tuples where to_kind = 'issue' and kind = 'part_of' and from_kind = 'plan'`, []any{keys}},
		{"runs", `
			select count(*) filter (where to_id = any($1)), count(*) filter (where to_id <> all($1))
			from workflow_tuples where to_kind = 'issue' and kind = 'part_of' and from_kind = 'step'`, []any{keys}},
		{"filings", `
			select count(*) filter (where issue_key = any($1)), count(*) filter (where issue_key <> all($1))
			from events where type = 'issue.created' and actor ->> 'kind' = 'session' and issue_key is not null`, []any{keys}},
		{"session events", `
			select count(*) filter (where issue_key = any($1)), count(*) filter (where issue_key <> all($1))
			from events where actor ->> 'kind' = 'session' and issue_key is not null`, []any{keys}},
	} {
		var inScope, outside int64
		if err := pool.QueryRow(t.Context(), part.statement, part.args...).Scan(&inScope, &outside); err != nil {
			t.Fatalf("weigh the %s: %v", part.what, err)
		}
		if inScope == 0 || outside < 10*inScope {
			t.Fatalf("the admission page's scope of %d issues holds %d %s and the rest of the database %d, and the fixture needs some in it and ten times as many outside it",
				len(keys), inScope, part.what, outside)
		}
		t.Logf("%s: %d in the admission page's scope of %d issues, %d outside it", part.what, inScope, len(keys), outside)
	}
}

// checkRead finds read's statements among those page sent and holds each, under each plan, to the
// read's bound; then runs its controls, the base's statements on the same data, and holds each to
// failing the same check where it can tell. A page that sent none of a read it must send fails,
// naming the read. A cold page is not held to a read only a warm page sends (warmOnly), and a warm
// page may send none of the reads by issue (keyedReads), since it sends them only for the issues
// its inputs named, which requireWarm holds it to.
func checkRead(t *testing.T, explain *explainer, pool *store.Pool, connection explaintest.Session, page tracedPage, read boundedRead) {
	t.Helper()
	if read.warmOnly && !page.warm {
		return
	}
	sent := sentRead(page, read)
	if len(sent) == 0 {
		if read.name == "sessionIssues" && len(page.sessions) == 0 && len(page.namedIssues()) == 0 {
			t.Logf("%s holds no event, so it sends no %s, the events page's read", page.name, read.name)
			return
		}
		if page.warm && slices.Contains([]string{"observations", "plans", "runs"}, read.name) {
			t.Logf("%s sends no %s: its process holds those inputs of every issue its inputs did not name", page.name, read.name)
			return
		}
		t.Errorf("%s: %s sent no statement of the read, which is %s", read.name, page.name, read.finds)
		return
	}
	bound := read.bound(t, page, sent)
	for _, mode := range planModes {
		plans := make([]json.RawMessage, 0, len(sent))
		for _, statement := range sent {
			plans = append(plans, explain.explain(mode, pool, connection, statement.SQL, statement.Args))
		}
		where := page.name + " " + mode.name
		total := requireWithinBound(t, read.name, where, plans, bound)
		for _, table := range slices.Sorted(maps.Keys(bound)) {
			t.Logf("%s, %s, %d statements: read %.0f rows of %s, bound %.0f (%s)", read.name, where, len(sent), total[table], table,
				bound[table].rows, bound[table].of)
		}
	}
	if read.controls == nil {
		return
	}
	for _, control := range read.controls(t, page, sent) {
		for _, mode := range planModes {
			plan := explainControl(t, explain, pool, connection, mode, control)
			subject := fmt.Sprintf("the base's %s statement (%s), %s %s", read.name, baseCommit, page.name, mode.name)
			if read.cannotTell != nil {
				if why := read.cannotTell(t, plan); why != "" {
					t.Logf("%s: the control cannot tell, since %s:\n%s", subject, why, explaintest.Outline(t, plan))
					continue
				}
			}
			explaintest.RequireControlFails(t, subject, "the control", read.controlCannotTell, plan, func(tb testing.TB) {
				requireWithinBound(tb, read.name+" at "+baseCommit, page.name+" "+mode.name, []json.RawMessage{plan}, bound)
			})
		}
	}
}

// explainControl is the control's plan under mode: on pool and connection, or, for an
// unindexed control, inside a rolled-back transaction with events_issue_created_by_session,
// events_session_issue_created and issue_sessions_session removed.
// Both custom and generic EXPLAIN run inside that transaction, so no other statement reads
// events or issue_sessions while the drops hold the tables.
func explainControl(t *testing.T, explain *explainer, pool *store.Pool, connection explaintest.Session, mode planMode, control baseRun) json.RawMessage {
	t.Helper()
	if !control.unindexed {
		return explain.explain(mode, pool, connection, control.statement, control.args)
	}
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		drop index if exists events_issue_created_by_session, events_session_issue_created, issue_sessions_session`); err != nil {
		t.Fatalf("drop events_issue_created_by_session, events_session_issue_created and issue_sessions_session for the control: %v", err)
	}
	return explain.explain(mode, tx, tx, control.statement, control.args)
}
